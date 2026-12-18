// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package httpcall

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"uuid"

	"github.com/hashicorp/golang-lru/v2/expirable"

	"corbie.sh/httpguard"
	"corbie.sh/routing/policy"
	"corbie.sh/telemetry"
)

// Request signing headers. They are the webhook signing scheme the endpoint
// resource has always used, so a receiver verifies a script call the same way
// it verified a webhook. The listener and revision headers identify the
// script that made the call.
const (
	RequestIDHeader    = "X-Corbie-Webhook-ID"
	TimestampHeader    = "X-Corbie-Timestamp"
	SignatureHeader    = "X-Corbie-Signature"
	SignatureKIDHeader = "X-Corbie-Signature-Kid"
	ListenerHeader     = "X-Corbie-Listener"
	RevisionHeader     = "X-Corbie-Revision"
)

// Request and response bounds. Every one is a compiled constant.
const (
	MaxRequestHeaders     = 16
	MaxHeaderValueBytes   = 1024
	MaxConcurrentPerEndpt = 8
	BreakerFailures       = 5
	BreakerOpenFor        = 30 * time.Second

	endpointCacheSize = 4096
	endpointCacheTTL  = 30 * time.Second
)

// ErrEndpointUnavailable reports that an endpoint cannot be resolved for
// calling (unknown, inactive, or without a signing secret).
var ErrEndpointUnavailable = errors.New("endpoint is unavailable")

// Endpoint is a resolved, callable endpoint with its signing material. The
// secret and credential stay inside this package; scripts never see them.
type Endpoint struct {
	ID         uuid.UUID
	Ref        string
	URL        string
	SigningKID string
	Secret     string
	// CredentialHeader and CredentialValue, when set, authenticate calls to a
	// third-party API. Such calls are sent with the credential instead of
	// Corbie's signature and X-Corbie- headers.
	CredentialHeader string
	CredentialValue  string
}

// Resolver loads a tenant-owned active endpoint by reference. Lookups are
// always tenant-scoped.
type Resolver interface {
	ResolveEndpoint(ctx context.Context, tenantID uuid.UUID, ref string) (Endpoint, error)
}

// Metrics receives one observation per call. Implementations must be cheap
// and must not block.
type Metrics interface {
	RecordCall(ctx context.Context, tenantID, listenerID uuid.UUID, endpoint, outcome string, duration time.Duration)
}

// Client performs script HTTP calls to registered endpoints. It is safe for
// concurrent use; create one per process.
type Client struct {
	logger   *slog.Logger
	resolver Resolver
	http     *http.Client
	metrics  Metrics
	now      func() time.Time

	endpoints *expirable.LRU[endpointKey, Endpoint]

	mu       sync.Mutex
	breakers map[endpointKey]*breaker
	inFlight map[endpointKey]int
}

type endpointKey struct {
	tenantID uuid.UUID
	ref      string
}

type breaker struct {
	failures  int
	openUntil time.Time
}

// Options configures a Client. Blocked lists extra destination CIDRs to
// refuse on top of the non-public ranges httpguard always refuses.
type Options struct {
	// Logger receives endpoint resolution and call failures; nil uses slog.Default.
	Logger   *slog.Logger
	Resolver Resolver
	Metrics  Metrics
	Blocked  []string
	// AllowPrivate permits non-public destinations. Development only.
	AllowPrivate bool
	// Transport overrides the guarded transport. Tests only.
	Transport http.RoundTripper
}

// New returns a client whose transport dials only public destinations,
// verifies TLS, and never follows redirects.
func New(options Options) *Client {
	transport := options.Transport
	if transport == nil {
		dialer := httpguard.SafeDialer{
			Context:      "script http",
			Blocked:      httpguard.ParseBlockedPrefixes(options.Blocked),
			AllowPrivate: options.AllowPrivate,
			Resolver:     net.DefaultResolver,
			Dialer:       net.Dialer{Timeout: policy.MaxHTTPTimeout, KeepAlive: 30 * time.Second},
		}
		transport = &http.Transport{
			DialContext:         dialer.DialContext,
			ForceAttemptHTTP2:   true,
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: MaxConcurrentPerEndpt,
			IdleConnTimeout:     60 * time.Second,
			TLSHandshakeTimeout: policy.MaxHTTPTimeout,
		}
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		logger:   logger,
		resolver: options.Resolver,
		metrics:  options.Metrics,
		now:      time.Now,
		http: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		endpoints: expirable.NewLRU[endpointKey, Endpoint](endpointCacheSize, nil, endpointCacheTTL),
		breakers:  make(map[endpointKey]*breaker),
		inFlight:  make(map[endpointKey]int),
	}
}

// Caller binds the client to one invocation's tenant, listener, and
// revision. Every call is attributed to all three.
func (c *Client) Caller(tenantID, listenerID, revisionID uuid.UUID) policy.HTTPCaller {
	return &caller{client: c, tenantID: tenantID, listenerID: listenerID, revisionID: revisionID}
}

type caller struct {
	client     *Client
	tenantID   uuid.UUID
	listenerID uuid.UUID
	revisionID uuid.UUID
}

// Call performs one signed, guarded request to the named endpoint.
func (c *caller) Call(ctx context.Context, request policy.HTTPRequest) policy.HTTPResponse {
	startedAt := c.client.now()
	response := c.client.call(ctx, c, request)
	response.Duration = c.client.now().Sub(startedAt)
	if c.client.metrics != nil {
		outcome := "ok"
		switch {
		case response.Err != "":
			outcome = "error"
		case response.Status >= 500:
			outcome = "5xx"
		case response.Status >= 400:
			outcome = "4xx"
		}
		c.client.metrics.RecordCall(ctx, c.tenantID, c.listenerID, request.Endpoint, outcome, response.Duration)
	}
	return response
}

var methods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}

var tokenPattern = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// ValidateRequestHeader reports whether a script may set a request header.
// Settable: accept, accept-language, content-type, idempotency-key, and any
// x- name outside the host-owned x-corbie- prefix. Everything else is
// refused, which by construction excludes host, content-length,
// transfer-encoding, connection, proxy-*, authorization, and cookie.
func ValidateRequestHeader(name, value string) error {
	if !tokenPattern.MatchString(name) {
		return fmt.Errorf("request header name %q is not a valid token", name)
	}
	lower := strings.ToLower(name)
	switch {
	case lower == "accept", lower == "accept-language", lower == "content-type", lower == "idempotency-key":
	case strings.HasPrefix(lower, "x-corbie-"):
		return fmt.Errorf("request header %q uses a host-owned prefix", name)
	case strings.HasPrefix(lower, "x-"):
	default:
		return fmt.Errorf("request header %q is not settable", name)
	}
	if len(value) > MaxHeaderValueBytes || strings.ContainsAny(value, "\r\n\x00") {
		return fmt.Errorf("request header %q value must be at most %d bytes without line breaks", name, MaxHeaderValueBytes)
	}
	return nil
}

// MaxCredentialValueBytes bounds a stored endpoint credential's header value.
const MaxCredentialValueBytes = 4096

// ValidateCredentialHeader reports whether an endpoint credential may be sent
// as name: value. The name is Authorization or an x- header outside the
// host-owned x-corbie- prefix; the value is non-empty, bounded, and free of
// line breaks.
func ValidateCredentialHeader(name, value string) error {
	if !tokenPattern.MatchString(name) {
		return fmt.Errorf("credential header name %q is not a valid token", name)
	}
	lower := strings.ToLower(name)
	switch {
	case strings.HasPrefix(lower, "x-corbie-"):
		return fmt.Errorf("credential header %q uses a host-owned prefix", name)
	case lower == "authorization", strings.HasPrefix(lower, "x-"):
	default:
		return fmt.Errorf("credential header %q must be Authorization or an X- header", name)
	}
	if strings.TrimSpace(value) == "" || len(value) > MaxCredentialValueBytes || strings.ContainsAny(value, "\r\n\x00") {
		return fmt.Errorf("credential value must be 1 to %d bytes without line breaks", MaxCredentialValueBytes)
	}
	return nil
}

func (c *Client) call(ctx context.Context, caller *caller, request policy.HTTPRequest) policy.HTTPResponse {
	if refusal := checkRequest(request); refusal != "" {
		return policy.HTTPResponse{Err: refusal}
	}
	key := endpointKey{tenantID: caller.tenantID, ref: request.Endpoint}
	endpoint, ok := c.resolve(ctx, caller, key)
	if !ok {
		return policy.HTTPResponse{Err: policy.HTTPErrorEndpointUnavailable}
	}
	release, refusal := c.admit(key)
	if refusal != "" {
		return policy.HTTPResponse{Err: refusal}
	}
	defer release()

	callCtx, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()
	call := &attempt{caller: caller, key: key, endpoint: endpoint}
	httpRequest, refusal := c.build(callCtx, call, request)
	if refusal != "" {
		return policy.HTTPResponse{Err: refusal}
	}
	return c.send(callCtx, call, httpRequest)
}

// attempt is one call as operator logs describe it. target is the request URL once it is built.
type attempt struct {
	caller   *caller
	key      endpointKey
	endpoint Endpoint
	target   *url.URL
}

// build prepares the authenticated request for call. Its failures come from the endpoint's stored
// configuration or from Corbie, never from the script, so they are logged for operators; the
// script sees only the generic refusal.
func (c *Client) build(ctx context.Context, call *attempt, request policy.HTTPRequest) (*http.Request, string) {
	target, err := url.Parse(call.endpoint.URL)
	if err == nil && target.Scheme != "https" {
		err = fmt.Errorf("endpoint URL scheme %q is not https", target.Scheme)
	}
	if err != nil {
		c.logFailure(ctx, call, "routing script endpoint URL is invalid", err)
		return nil, policy.HTTPErrorEndpointURLInvalid
	}
	addQuery(target, request.Query)
	call.target = target

	httpRequest, err := http.NewRequestWithContext(ctx, request.Method, target.String(), bytes.NewReader(request.Body))
	if err != nil {
		c.logFailure(ctx, call, "routing script request could not be built", err)
		return nil, policy.HTTPErrorRequestBuild
	}
	for name, value := range request.Headers {
		httpRequest.Header.Set(name, value)
	}
	if refusal, err := c.authenticate(httpRequest, request.Body, call.endpoint, call.caller); err != nil {
		c.logFailure(ctx, call, "routing script request could not be authenticated", err)
		return nil, refusal
	}
	return httpRequest, ""
}

// logFailure records why call failed. The endpoint URL is reduced to its host and the error is
// redacted and bounded, because the URL and the script's query may carry credentials or message
// data. The call is not retried here: the script decides what a failure means.
func (c *Client) logFailure(ctx context.Context, call *attempt, message string, err error) {
	args := []any{
		"tenant_id", call.caller.tenantID.String(), "listener_id", call.caller.listenerID.String(),
		"revision_id", call.caller.revisionID.String(), "endpoint", call.key.ref,
		"endpoint_id", call.endpoint.ID.String(),
	}
	if call.target != nil {
		args = append(args, "host", call.target.Host)
	}
	args = append(args, "err", RedactError(err, call.target), "will_retry", false)
	telemetry.LoggerWithTrace(c.logger, ctx).WarnContext(ctx, message, args...)
}

// checkRequest refuses a method or headers a script may not send.
func checkRequest(request policy.HTTPRequest) string {
	if !methods[request.Method] {
		return fmt.Sprintf("method %q is not allowed", request.Method)
	}
	if len(request.Headers) > MaxRequestHeaders {
		return fmt.Sprintf("at most %d request headers are allowed", MaxRequestHeaders)
	}
	for name, value := range request.Headers {
		if err := ValidateRequestHeader(name, value); err != nil {
			return err.Error()
		}
	}
	return ""
}

// resolve finds the caller's tenant's endpoint. The script only ever sees "unavailable". This is
// the boundary that can tell a tenant's inactive endpoint from a Vault or database failure, so the
// latter is logged here for operators.
func (c *Client) resolve(ctx context.Context, caller *caller, key endpointKey) (Endpoint, bool) {
	endpoint, err := c.endpoint(ctx, key)
	if err == nil {
		return endpoint, true
	}
	logger := telemetry.LoggerWithTrace(c.logger, ctx)
	if errors.Is(err, ErrEndpointUnavailable) {
		logger.DebugContext(ctx, "routing script endpoint unavailable",
			"tenant_id", caller.tenantID.String(), "endpoint", key.ref, "err", err)
	} else {
		logger.WarnContext(ctx, "routing script endpoint could not be resolved",
			"tenant_id", caller.tenantID.String(), "listener_id", caller.listenerID.String(),
			"endpoint", key.ref, "err", err, "will_retry", false)
	}
	return Endpoint{}, false
}

// addQuery adds the script's query parameters to target in name order, after any the endpoint URL
// has.
func addQuery(target *url.URL, params map[string]string) {
	if len(params) == 0 {
		return
	}
	query := target.Query()
	names := make([]string, 0, len(params))
	for name := range params {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		query.Add(name, params[name])
	}
	target.RawQuery = query.Encode()
}

// authenticate sets the endpoint's credential, or Corbie's identifiers and signature. On failure it
// returns the script's refusal and the cause for the operator log.
func (c *Client) authenticate(httpRequest *http.Request, body []byte, endpoint Endpoint, caller *caller) (string, error) {
	if endpoint.CredentialHeader != "" {
		// A third-party API: the credential is set last so a script header of
		// the same name cannot replace it, and no Corbie identifiers leave.
		if err := ValidateCredentialHeader(endpoint.CredentialHeader, endpoint.CredentialValue); err != nil {
			// The validation error names the header, never the value.
			return policy.HTTPErrorAuthInvalid, err
		}
		httpRequest.Header.Set(endpoint.CredentialHeader, endpoint.CredentialValue)
		return "", nil
	}
	httpRequest.Header.Set(ListenerHeader, caller.listenerID.String())
	httpRequest.Header.Set(RevisionHeader, caller.revisionID.String())
	if err := Sign(httpRequest, body, uuid.New().String(), endpoint.SigningKID, endpoint.Secret, c.now()); err != nil {
		return policy.HTTPErrorSigningFailed, err
	}
	return "", nil
}

// send makes the request and reads at most the response size a script may see; a transport
// failure or a 5xx counts against the endpoint. A failure is logged with its redacted cause; the
// script sees only the generic refusal.
func (c *Client) send(callCtx context.Context, call *attempt, httpRequest *http.Request) policy.HTTPResponse {
	httpResponse, err := c.http.Do(httpRequest)
	if err != nil {
		c.recordResult(call.key, false)
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			c.logFailure(callCtx, call, "routing script endpoint call timed out", err)
			return policy.HTTPResponse{Err: policy.HTTPErrorTimeout}
		}
		c.logFailure(callCtx, call, "routing script endpoint call failed", err)
		return policy.HTTPResponse{Err: policy.HTTPErrorTransport}
	}
	defer func() { _ = httpResponse.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(httpResponse.Body, policy.MaxHTTPResponseBodyBytes))
	if err != nil {
		c.recordResult(call.key, false)
		c.logFailure(callCtx, call, "routing script endpoint response could not be read", err)
		return policy.HTTPResponse{Err: policy.HTTPErrorResponseBodyRead}
	}
	c.recordResult(call.key, httpResponse.StatusCode < 500)
	return policy.HTTPResponse{Status: httpResponse.StatusCode, Headers: responseHeaders(httpResponse.Header), Body: body}
}

// responseHeaders keeps content-type, retry-after, and x- headers; cookies
// and hop-by-hop fields never reach the script.
func responseHeaders(header http.Header) map[string]string {
	out := map[string]string{}
	for name, values := range header {
		lower := strings.ToLower(name)
		if lower == "content-type" || lower == "retry-after" || strings.HasPrefix(lower, "x-") {
			value := strings.Join(values, ", ")
			if len(value) > MaxHeaderValueBytes {
				value = value[:MaxHeaderValueBytes]
			}
			out[lower] = value
			if len(out) >= MaxRequestHeaders {
				break
			}
		}
	}
	return out
}

func (c *Client) endpoint(ctx context.Context, key endpointKey) (Endpoint, error) {
	if endpoint, ok := c.endpoints.Get(key); ok {
		return endpoint, nil
	}
	if c.resolver == nil {
		return Endpoint{}, ErrEndpointUnavailable
	}
	endpoint, err := c.resolver.ResolveEndpoint(ctx, key.tenantID, key.ref)
	if err != nil {
		return Endpoint{}, err
	}
	c.endpoints.Add(key, endpoint)
	return endpoint, nil
}

// admit applies the per-endpoint breaker and concurrency cap, so a dead or
// slow endpoint degrades to the script's error branch instead of consuming
// the timeout on every message or occupying the listener's session pool.
func (c *Client) admit(key endpointKey) (func(), string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if b := c.breakers[key]; b != nil && c.now().Before(b.openUntil) {
		return nil, policy.HTTPErrorCircuitOpen
	}
	if c.inFlight[key] >= MaxConcurrentPerEndpt {
		return nil, policy.HTTPErrorConcurrencyLimit
	}
	c.inFlight[key]++
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.inFlight[key]--
		if c.inFlight[key] <= 0 {
			delete(c.inFlight, key)
		}
	}, ""
}

func (c *Client) recordResult(key endpointKey, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ok {
		delete(c.breakers, key)
		return
	}
	b := c.breakers[key]
	if b == nil {
		b = &breaker{}
		c.breakers[key] = b
	}
	b.failures++
	if b.failures >= BreakerFailures {
		b.openUntil = c.now().Add(BreakerOpenFor)
		b.failures = 0
	}
}

// Sign signs a request with HMAC-SHA256 over the timestamp, request ID,
// method, host, canonical request target, and payload hash, and sets the
// signing headers. The secret is used only for the MAC.
func Sign(req *http.Request, payload []byte, requestID, signingKID, secret string, now time.Time) error {
	if req == nil || req.URL == nil {
		return errors.New("request URL is required")
	}
	if strings.TrimSpace(requestID) == "" {
		return errors.New("request ID is required")
	}
	bodyHash := sha256.Sum256(payload)
	timestamp := strconv.FormatInt(now.UTC().Unix(), 10)
	canonical := strings.Join([]string{
		timestamp,
		requestID,
		req.Method,
		strings.ToLower(req.URL.Host),
		CanonicalRequestTarget(req.URL),
		hex.EncodeToString(bodyHash[:]),
	}, "\n")
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(canonical))
	req.Header.Set(RequestIDHeader, requestID)
	req.Header.Set(TimestampHeader, timestamp)
	req.Header.Set(SignatureKIDHeader, signingKID)
	req.Header.Set(SignatureHeader, "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return nil
}

// CanonicalRequestTarget returns the escaped path plus raw query used in the
// signature; an empty path is "/".
func CanonicalRequestTarget(u *url.URL) string {
	target := u.EscapedPath()
	if target == "" {
		target = "/"
	}
	if u.RawQuery != "" {
		target += "?" + u.RawQuery
	}
	return target
}
