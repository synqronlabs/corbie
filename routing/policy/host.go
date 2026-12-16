// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"
	"unicode"

	"uuid"

	"corbie.sh/mail/mailaddr"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/recipientsets"
)

// HTTP budgets. Every one is a compiled constant.
const (
	// MaxHTTPCalls is the number of corbie.http calls per invocation.
	MaxHTTPCalls = 2
	// DefaultHTTPTimeout applies when a script does not ask for timeout_ms.
	DefaultHTTPTimeout = 100 * time.Millisecond
	// MaxHTTPTimeout is the per-call ceiling.
	MaxHTTPTimeout = 800 * time.Millisecond
	// MaxHTTPRequestBodyBytes bounds request bodies across one invocation.
	MaxHTTPRequestBodyBytes = 32 * 1024
	// MaxHTTPResponseBodyBytes bounds one response body shown to the script.
	MaxHTTPResponseBodyBytes = 64 * 1024

	maxSlugBytes    = 64
	maxPatternBytes = 1024
)

// HTTPRequest is one script-chosen request to a registered endpoint. The URL
// is the endpoint's; the script chooses only these fields.
type HTTPRequest struct {
	Endpoint string
	Method   string
	Headers  map[string]string
	Query    map[string]string
	Body     []byte
	Timeout  time.Duration
}

// HTTPResponse is the bounded response a script sees. Err is set for a
// transport failure, a refused request, or an open breaker; it is a value the
// script branches on, never an exception.
type HTTPResponse struct {
	Status   int
	Headers  map[string]string
	Body     []byte
	Err      string
	Duration time.Duration
}

// HTTPCaller performs registered-endpoint calls. internal/httpendpoints
// implements it for the runtime; the simulator supplies stubs.
type HTTPCaller interface {
	Call(ctx context.Context, request HTTPRequest) HTTPResponse
}

// HTTPCallRecord is the audit record of one call. Response bodies are never
// recorded.
type HTTPCallRecord struct {
	Endpoint      string `json:"endpoint"`
	Status        int    `json:"status"`
	DurationMS    int64  `json:"duration_ms"`
	TimeoutMS     int64  `json:"timeout_ms"`
	RequestBytes  int    `json:"request_bytes"`
	ResponseBytes int    `json:"response_bytes"`
	Error         string `json:"error,omitempty"`
	// Cached reports that the response came from an identical earlier call in
	// the same transaction; the endpoint was not called again.
	Cached bool `json:"cached,omitempty"`
}

// TraceEntry is one host call made by a simulated run.
type TraceEntry struct {
	Op     string `json:"op"`
	Detail string `json:"detail,omitempty"`
}

// host serves one invocation's facts and helpers to the sandbox.
type host struct {
	facts  *mailfacts.Facts
	deps   Dependencies
	sets   recipientsets.Source
	http   HTTPCaller
	trace  bool
	budget time.Time
	// httpCache and revisionID let repeated identical corbie.http calls in one
	// transaction share a response.
	httpCache  *HTTPCache
	revisionID uuid.UUID

	httpCalls    []HTTPCallRecord
	requestBytes int
	traceEntries []TraceEntry
	patterns     map[string]*regexp.Regexp
	// infraErr records an infrastructure failure observed during a helper
	// call (for example a recipient-set load error). The script sees an error,
	// but the invocation is classified as an infrastructure fault.
	infraErr error
}

// Fact implements luabox.Host by serving one mail fact group.
func (h *host) Fact(path string) (any, bool) {
	if h.trace {
		h.traceEntries = append(h.traceEntries, TraceEntry{Op: "get", Detail: path})
	}
	return h.facts.Lookup(path)
}

// Call implements luabox.Host by dispatching one corbie helper or effect call.
func (h *host) Call(ctx context.Context, op string, args []any) (any, error) {
	if h.trace {
		h.traceEntries = append(h.traceEntries, TraceEntry{Op: op})
	}
	switch op {
	case "sets.contains":
		return h.setsContains(args, false)
	case "sets.any":
		return h.setsContains(args, true)
	case "cidr.contains":
		return cidrContains(stringArg(args, 0), stringArg(args, 1))
	case "addr.domain", "addr.local", "addr.normalize":
		return addressCall(op, stringArg(args, 0)), nil
	case "text.slugify":
		return Slugify(stringArg(args, 0)), nil
	case "text.matches":
		return h.matches(stringArg(args, 0), stringArg(args, 1))
	case "hash.sha256_hex":
		sum := sha256.Sum256([]byte(stringArg(args, 0)))
		return hex.EncodeToString(sum[:]), nil
	case "json.encode":
		return jsonEncode(args)
	case "json.decode":
		value, err := decodeJSON([]byte(stringArg(args, 0)))
		if err != nil {
			return []any{false, "invalid JSON: " + err.Error()}, nil
		}
		return []any{true, value}, nil
	case "http":
		return h.callHTTP(ctx, args)
	}
	return nil, fmt.Errorf("unknown host call %q", op)
}

// addressCall answers corbie.addr's calls; an address that does not parse gives nil.
func addressCall(op, address string) any {
	if op == "addr.normalize" {
		normalized, err := mailaddr.NormalizeMailbox(address)
		if err != nil {
			return nil
		}
		return normalized
	}
	mailbox, err := mailaddr.ParseEnvelope(address)
	if err != nil {
		return nil
	}
	if op == "addr.domain" {
		return strings.ToLower(mailbox.Domain)
	}
	return mailbox.LocalPart
}

func jsonEncode(args []any) (any, error) {
	if len(args) == 0 {
		return "null", nil
	}
	encoded, err := json.Marshal(args[0])
	if err != nil {
		return nil, fmt.Errorf("corbie.json:encode: %w", err)
	}
	return string(encoded), nil
}

// matches reports whether text matches an RE2 regular expression. RE2 runs
// in linear time, so a pattern cannot backtrack exponentially. Compiled
// patterns are cached for the invocation.
func (h *host) matches(text, pattern string) (any, error) {
	if len(pattern) > maxPatternBytes {
		return nil, fmt.Errorf("corbie.text:matches pattern exceeds %d bytes", maxPatternBytes)
	}
	compiled, ok := h.patterns[pattern]
	if !ok {
		var err error
		compiled, err = regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("corbie.text:matches: invalid pattern: %w", err)
		}
		if h.patterns == nil {
			h.patterns = map[string]*regexp.Regexp{}
		}
		h.patterns[pattern] = compiled
	}
	return compiled.MatchString(text), nil
}

func stringArg(args []any, index int) string {
	if index >= len(args) {
		return ""
	}
	value, _ := args[index].(string)
	return value
}

func (h *host) setsContains(args []any, anyOf bool) (any, error) {
	ref := stringArg(args, 0)
	if !h.deps.Declares(DepSets, ref) {
		return nil, fmt.Errorf("recipient set %q is not declared under deps.sets", ref)
	}
	if h.sets == nil {
		return false, nil
	}
	var (
		found bool
		err   error
	)
	if anyOf {
		addresses := make([]string, 0)
		if list, ok := args[1].([]any); ok {
			for _, item := range list {
				if address, ok := item.(string); ok {
					addresses = append(addresses, address)
				}
			}
		}
		found, err = h.sets.AnyContains(ref, addresses)
	} else {
		found, err = h.sets.Contains(ref, stringArg(args, 1))
	}
	if err != nil {
		h.infraErr = fmt.Errorf("load recipient sets: %w", err)
		return nil, errors.New("recipient sets are temporarily unavailable")
	}
	return found, nil
}

func cidrContains(address, prefix string) (any, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		addrPort, portErr := netip.ParseAddrPort(address)
		if portErr != nil {
			return false, nil
		}
		ip = addrPort.Addr()
	}
	parsed, err := netip.ParsePrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("corbie.cidr:contains: invalid CIDR %q", prefix)
	}
	return parsed.Contains(ip.Unmap()) || parsed.Contains(ip), nil
}

// Slugify lowercases text and replaces every run of characters other than
// letters and digits with a single hyphen, trimmed and capped at 64 bytes.
func Slugify(text string) string {
	var b strings.Builder
	pendingHyphen := false
	for _, r := range strings.ToLower(text) {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			if pendingHyphen && b.Len() > 0 {
				b.WriteByte('-')
			}
			pendingHyphen = false
			b.WriteRune(r)
			if b.Len() >= maxSlugBytes {
				break
			}
			continue
		}
		pendingHyphen = true
	}
	return strings.TrimRight(b.String(), "-")
}

func (h *host) callHTTP(ctx context.Context, args []any) (any, error) {
	request, err := h.httpRequest(args)
	if err != nil {
		return nil, err
	}
	response, cached := h.httpResponse(ctx, request)
	if len(response.Body) > MaxHTTPResponseBodyBytes {
		response.Body = response.Body[:MaxHTTPResponseBodyBytes]
	}
	record := HTTPCallRecord{
		Endpoint:      request.Endpoint,
		RequestBytes:  len(request.Body),
		TimeoutMS:     max(request.Timeout, 0).Milliseconds(),
		Cached:        cached,
		Status:        response.Status,
		ResponseBytes: len(response.Body),
		Error:         response.Err,
	}
	if !cached {
		record.DurationMS = response.Duration.Milliseconds()
	}
	h.httpCalls = append(h.httpCalls, record)
	if h.trace {
		h.traceEntries = append(h.traceEntries, TraceEntry{Op: "http.response", Detail: fmt.Sprintf("%s status=%d error=%q", request.Endpoint, response.Status, response.Err)})
	}
	return httpResult(response), nil
}

// httpRequest checks a corbie.http call against the revision's dependencies and the
// invocation's limits, counts its body against them, and builds the request.
func (h *host) httpRequest(args []any) (HTTPRequest, error) {
	options, _ := firstMap(args)
	endpoint, _ := options["ref"].(string)
	if !h.deps.Declares(DepEndpoint, endpoint) {
		return HTTPRequest{}, fmt.Errorf("endpoint %q is not declared under deps.endpoint", endpoint)
	}
	if len(h.httpCalls) >= MaxHTTPCalls {
		return HTTPRequest{}, fmt.Errorf("corbie.http allows %d calls per invocation", MaxHTTPCalls)
	}
	method, _ := options["method"].(string)
	if method == "" {
		method = "POST"
	}
	body, _ := options["body"].(string)
	if h.requestBytes+len(body) > MaxHTTPRequestBodyBytes {
		return HTTPRequest{}, fmt.Errorf("corbie.http request bodies exceed %d bytes for this invocation", MaxHTTPRequestBodyBytes)
	}
	h.requestBytes += len(body)

	timeout, err := h.httpTimeout(options["timeout_ms"])
	if err != nil {
		return HTTPRequest{}, err
	}
	headers, err := stringMap(options["headers"], "headers")
	if err != nil {
		return HTTPRequest{}, err
	}
	query, err := stringMap(options["query"], "query")
	if err != nil {
		return HTTPRequest{}, err
	}
	return HTTPRequest{
		Endpoint: endpoint,
		Method:   strings.ToUpper(method),
		Headers:  headers,
		Query:    query,
		Body:     []byte(body),
		Timeout:  timeout,
	}, nil
}

// httpTimeout is the script's timeout, or the default, within the maximum and the invocation's
// remaining budget.
func (h *host) httpTimeout(option any) (time.Duration, error) {
	timeout := DefaultHTTPTimeout
	if requested, ok := option.(int64); ok {
		if requested <= 0 {
			return 0, errors.New("corbie.http timeout_ms must be positive")
		}
		timeout = time.Duration(requested) * time.Millisecond
	}
	timeout = min(timeout, MaxHTTPTimeout)
	if !h.budget.IsZero() {
		timeout = min(timeout, time.Until(h.budget))
	}
	return timeout, nil
}

// httpResponse answers request from the transaction's cache, or makes it if the budget allows,
// and reports whether the answer was cached.
func (h *host) httpResponse(ctx context.Context, request HTTPRequest) (HTTPResponse, bool) {
	// Only a transaction with a cache pays for the request digest.
	var cacheKey httpCacheKey
	if h.httpCache != nil {
		cacheKey = httpRequestKey(h.revisionID, request)
	}
	if cached, ok := h.httpCache.get(cacheKey); ok {
		return cached, true
	}
	if request.Timeout <= 0 {
		return HTTPResponse{Err: HTTPErrorBudgetExhausted}, false
	}
	if h.http == nil {
		return HTTPResponse{Err: HTTPErrorUnavailable}, false
	}
	response := h.http.Call(ctx, request)
	h.httpCache.put(cacheKey, response)
	return response, false
}

// httpResult is what corbie.http returns to the script.
func httpResult(response HTTPResponse) map[string]any {
	result := map[string]any{"duration_ms": response.Duration.Milliseconds()}
	if response.Err != "" {
		result["error"] = response.Err
		return result
	}
	result["status"] = response.Status
	responseHeaders := make(map[string]any, len(response.Headers))
	for name, value := range response.Headers {
		responseHeaders[strings.ToLower(name)] = value
	}
	result["headers"] = responseHeaders
	result["body"] = string(response.Body)
	if parsed, err := decodeJSON(response.Body); err == nil {
		result["json"] = parsed
	}
	return result
}

func firstMap(args []any) (map[string]any, bool) {
	if len(args) == 0 {
		return map[string]any{}, false
	}
	value, ok := args[0].(map[string]any)
	if !ok {
		return map[string]any{}, false
	}
	return value, true
}

func stringMap(value any, field string) (map[string]string, error) {
	if value == nil || value == false {
		return nil, nil
	}
	entries, ok := value.(map[string]any)
	if !ok {
		if list, isList := value.([]any); isList && len(list) == 0 {
			return nil, nil
		}
		return nil, fmt.Errorf("corbie.http %s must be a table of strings", field)
	}
	out := make(map[string]string, len(entries))
	for key, item := range entries {
		switch typed := item.(type) {
		case string:
			out[key] = typed
		case int64, float64, bool:
			out[key] = fmt.Sprint(typed)
		default:
			return nil, fmt.Errorf("corbie.http %s[%q] must be a string", field, key)
		}
	}
	return out, nil
}

// decodeJSON parses a JSON document into sandbox values: integral numbers
// become int64 and the rest float64.
func decodeJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if decoder.More() {
		return nil, errors.New("trailing data after JSON value")
	}
	return convertJSON(value), nil
}

func convertJSON(value any) any {
	switch typed := value.(type) {
	case json.Number:
		if n, err := typed.Int64(); err == nil {
			return n
		}
		f, _ := typed.Float64()
		return f
	case []any:
		for i, item := range typed {
			typed[i] = convertJSON(item)
		}
		return typed
	case map[string]any:
		for key, item := range typed {
			typed[key] = convertJSON(item)
		}
		return typed
	}
	return value
}
