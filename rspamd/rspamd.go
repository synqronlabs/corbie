// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package rspamd provides an HTTP client for the Rspamd spam/malware scanning
// service. It covers the two operations needed by the MTA listener:
//
//   - Scan: POST raw MIME bytes to the proxy worker /checkv2 endpoint and
//     return a parsed [Verdict].
//   - Learn: POST raw MIME bytes to the controller /learnspam or /learnham
//     endpoint so Bayes classifiers improve over time.
//
// Both operations require a per-tenant corpus key in the form
// "tenant_id:mta_listener_id" which is forwarded to Rspamd via the User
// request header. Rspamd's per_user Bayes configuration uses this value to
// isolate each tenant's spam/ham statistics.
package rspamd

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// LearnAction selects whether a message is learned as spam or ham.
type LearnAction int

// Rspamd learn actions: train a message as spam or ham.
const (
	LearnSpam LearnAction = iota
	LearnHam
)

// Config holds the addresses for the Rspamd proxy worker and controller.
// Addr is used for scan requests (/checkv2). ControllerAddr is used for
// learn requests (/learnspam, /learnham). Production endpoints use HTTPS.
type Config struct {
	// Addr is the base URL of the Rspamd proxy worker (scan endpoint).
	Addr string
	// ControllerAddr is the base URL of the Rspamd controller (learn endpoint).
	ControllerAddr string
	// Timeout is applied to every HTTP round-trip. Zero means no timeout.
	Timeout time.Duration
	// TLSCAFile enables trust of the private scanner CA. Endpoints must use HTTPS.
	TLSCAFile string
	// ControllerPassword is sent only for learning, never with scan requests.
	ControllerPassword string
}

// Client is a stateless Rspamd HTTP client. Create one with [New] and reuse it
// across goroutines; the underlying *http.Client is safe for concurrent use.
type Client struct {
	cfg  Config
	http *http.Client
}

// New creates a new Client from cfg.
func New(cfg Config) (*Client, error) {
	baseTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("http.DefaultTransport has unexpected type %T", http.DefaultTransport)
	}
	transport := baseTransport.Clone()
	if strings.TrimSpace(cfg.TLSCAFile) != "" {
		for _, endpoint := range []string{cfg.Addr, cfg.ControllerAddr} {
			if endpoint == "" {
				continue
			}
			u, err := url.Parse(endpoint)
			if err != nil || u.Scheme != "https" || u.Host == "" {
				return nil, fmt.Errorf("rspamd: tls_ca_file requires HTTPS endpoints")
			}
		}
		pem, err := os.ReadFile(strings.TrimSpace(cfg.TLSCAFile))
		if err != nil {
			return nil, fmt.Errorf("rspamd: read CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("rspamd: CA file contains no certificates")
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	if cfg.ControllerPassword != "" {
		u, err := url.Parse(cfg.ControllerAddr)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, fmt.Errorf("rspamd: controller credentials require HTTPS")
		}
	}
	t := cfg.Timeout
	if t == 0 {
		t = 30 * time.Second
	}
	return &Client{
		cfg: cfg,
		http: &http.Client{Timeout: t, Transport: otelhttp.NewTransport(transport), CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}, nil
}

// ScanRequest carries the per-message metadata sent to Rspamd as HTTP headers.
// All fields are optional except User which is required for per-tenant Bayes.
type ScanRequest struct {
	// User is the per-tenant corpus key: "tenant_id:mta_listener_id".
	// Required for per-tenant Bayes classification. Rspamd ignores it when
	// missing or malformed, and the safety settings rule disables statistics
	// in that case.
	User string
	// From is the SMTP envelope sender address (MAIL FROM).
	From string
	// Rcpt lists the SMTP envelope recipients (RCPT TO) the scan covers. Each
	// is sent as its own Rcpt header, so one scan serves every recipient that
	// shares the same User corpus key.
	Rcpt []string
	// IP is the remote IP address of the connecting client.
	IP string
	// Helo is the EHLO/HELO hostname presented by the connecting client.
	Helo string
	// Hostname is the resolved hostname for the connecting IP, if available.
	Hostname string
	// QueueID is an opaque identifier used for Rspamd logging and deduplication.
	QueueID string
}

// Symbol is a single Rspamd symbol result as returned by /checkv2.
type Symbol struct {
	Name        string   `json:"name"`
	Score       float64  `json:"score"`
	MetricScore float64  `json:"metric_score"`
	Description string   `json:"description"`
	Options     []string `json:"options"`
}

// Verdict is the parsed response from an Rspamd /checkv2 call.
type Verdict struct {
	IsSkipped     bool               `json:"is_skipped"`
	Score         float64            `json:"score"`
	RequiredScore float64            `json:"required_score"`
	Action        string             `json:"action"`
	Thresholds    map[string]float64 `json:"thresholds"`
	Symbols       map[string]Symbol  `json:"symbols"`
	MessageID     string             `json:"message-id"`
	TimeReal      float64            `json:"time_real"`
	ScanTime      float64            `json:"scan_time"`
}

// IsSpam reports whether the Rspamd action indicates the message should be
// treated as spam. The check covers every action that is stronger than
// "no action" and "greylist", consistent with common Rspamd deployments.
func (v *Verdict) IsSpam() bool {
	switch strings.ToLower(v.Action) {
	case "add header", "rewrite subject", "soft reject", "reject":
		return true
	}
	return false
}

// HasMalware reports whether the CLAM_VIRUS symbol is present in the verdict,
// indicating that ClamAV identified at least one virus or malware signature.
func (v *Verdict) HasMalware() bool {
	_, ok := v.Symbols["CLAM_VIRUS"]
	return ok
}

// MalwareNames returns the ClamAV signature names reported in the CLAM_VIRUS
// symbol options (e.g. "Eicar-Signature"). Returns nil when no malware was
// detected.
func (v *Verdict) MalwareNames() []string {
	s, ok := v.Symbols["CLAM_VIRUS"]
	if !ok || len(s.Options) == 0 {
		return nil
	}
	return s.Options
}

// Scan posts rawMIME to the Rspamd /checkv2 endpoint and returns the parsed
// verdict. The scan is performed in the context of req.User so that Rspamd
// applies the correct per-tenant Bayes corpus.
func (c *Client) Scan(ctx context.Context, rawMIME []byte, req ScanRequest) (*Verdict, error) {
	return c.ScanReader(ctx, bytes.NewReader(rawMIME), req)
}

// ScanReader posts rawMIME to the Rspamd /checkv2 endpoint and returns the
// parsed verdict while streaming the request body from reader.
func (c *Client) ScanReader(ctx context.Context, rawMIME io.Reader, req ScanRequest) (_ *Verdict, err error) {
	url := strings.TrimRight(c.cfg.Addr, "/") + "/checkv2"

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, io.NopCloser(rawMIME))
	if err != nil {
		return nil, fmt.Errorf("rspamd: build scan request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "message/rfc822")
	setIfNonEmpty(httpReq, "User", req.User)
	setIfNonEmpty(httpReq, "From", req.From)
	for _, rcpt := range req.Rcpt {
		if rcpt != "" {
			httpReq.Header.Add("Rcpt", rcpt)
		}
	}
	setIfNonEmpty(httpReq, "IP", req.IP)
	setIfNonEmpty(httpReq, "Helo", req.Helo)
	setIfNonEmpty(httpReq, "Hostname", req.Hostname)
	setIfNonEmpty(httpReq, "Queue-Id", req.QueueID)

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("rspamd: scan: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("rspamd: scan: close response body: %w", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("rspamd: scan: unexpected status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}

	var verdict Verdict
	if err := json.NewDecoder(resp.Body).Decode(&verdict); err != nil {
		return nil, fmt.Errorf("rspamd: scan: decode response: %w", err)
	}
	if _, failed := verdict.Symbols["CLAM_VIRUS_FAIL"]; failed {
		return nil, fmt.Errorf("rspamd: antivirus scan unavailable")
	}

	return &verdict, nil
}

// Learn posts rawMIME to the Rspamd controller /learnspam or /learnham
// endpoint, training the Bayes classifier for the corpus identified by user
// ("tenant_id:mta_listener_id"). It returns nil on success and a descriptive
// error otherwise.
//
// Learn should only be called after the inbound transaction has been split
// into independent per-recipient contexts so the correct user key is known.
func (c *Client) Learn(ctx context.Context, rawMIME []byte, action LearnAction, user string) (err error) {
	var path string
	switch action {
	case LearnSpam:
		path = "/learnspam"
	case LearnHam:
		path = "/learnham"
	default:
		return fmt.Errorf("rspamd: learn: unknown action %d", action)
	}

	url := strings.TrimRight(c.cfg.ControllerAddr, "/") + path

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(rawMIME))
	if err != nil {
		return fmt.Errorf("rspamd: build learn request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "message/rfc822")
	setIfNonEmpty(httpReq, "User", user)
	setIfNonEmpty(httpReq, "Password", c.cfg.ControllerPassword)

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return fmt.Errorf("rspamd: learn: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("rspamd: learn: close response body: %w", closeErr)
		}
	}()

	// Rspamd returns 200 (already learned) or 208 (freshly learned). Both are
	// success; anything else is an error.
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAlreadyReported {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("rspamd: learn: unexpected status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}

	return nil
}

// PingProxy checks that the Rspamd proxy worker scan endpoint is reachable.
func (c *Client) PingProxy(ctx context.Context) error {
	return c.ping(ctx, c.cfg.Addr, "proxy")
}

// PingController checks that the Rspamd controller learn endpoint is reachable.
func (c *Client) PingController(ctx context.Context) error {
	return c.ping(ctx, c.cfg.ControllerAddr, "controller")
}

func (c *Client) ping(ctx context.Context, baseURL, label string) (err error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return fmt.Errorf("rspamd: %s addr is empty", label)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/ping", nil)
	if err != nil {
		return fmt.Errorf("rspamd: build %s ping request: %w", label, err)
	}
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return fmt.Errorf("rspamd: %s ping: %w", label, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("rspamd: %s ping: close response body: %w", label, closeErr)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("rspamd: %s ping: unexpected status %d: %s", label, resp.StatusCode, bytes.TrimSpace(body))
	}
	return nil
}

func setIfNonEmpty(r *http.Request, key, value string) {
	if value != "" {
		r.Header.Set(key, value)
	}
}
