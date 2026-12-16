// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package httpcall

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"uuid"

	"corbie.sh/routing/policy"
)

type staticResolver struct {
	endpoint Endpoint
	err      error
}

func (r staticResolver) ResolveEndpoint(context.Context, uuid.UUID, string) (Endpoint, error) {
	return r.endpoint, r.err
}

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	client := New(Options{
		Resolver:  staticResolver{endpoint: Endpoint{Ref: "risk", URL: server.URL + "/check?static=1", SigningKID: "whk_1", Secret: "whsec_test"}},
		Transport: server.Client().Transport,
	})
	return client
}

func request() policy.HTTPRequest {
	return policy.HTTPRequest{Endpoint: "risk", Method: "POST", Body: []byte(`{"a":1}`), Timeout: time.Second,
		Headers: map[string]string{"content-type": "application/json", "X-Trace": "t1"}, Query: map[string]string{"q": "a b"}}
}

func TestCallSignsAndBoundsResponse(t *testing.T) {
	var seen *http.Request
	var body []byte
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		seen = r
		body, _ = io.ReadAll(r.Body)
		w.Header().Set("Set-Cookie", "secret=1")
		w.Header().Set("X-Score", "9")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(strings.Repeat("x", policy.MaxHTTPResponseBodyBytes+10)))
	})
	listenerID, revisionID := uuid.New(), uuid.New()
	response := client.Caller(uuid.New(), listenerID, revisionID).Call(context.Background(), request())
	if response.Err != "" || response.Status != 200 {
		t.Fatalf("response = %+v", response)
	}
	if len(response.Body) != policy.MaxHTTPResponseBodyBytes {
		t.Fatalf("body length = %d", len(response.Body))
	}
	if _, ok := response.Headers["set-cookie"]; ok || response.Headers["x-score"] != "9" {
		t.Fatalf("headers = %v", response.Headers)
	}
	if seen.URL.Query().Get("q") != "a b" || seen.URL.Query().Get("static") != "1" {
		t.Fatalf("query = %v", seen.URL.RawQuery)
	}
	if seen.Header.Get(ListenerHeader) != listenerID.String() || seen.Header.Get(RevisionHeader) != revisionID.String() {
		t.Fatalf("attribution headers missing: %v", seen.Header)
	}
	if !strings.HasPrefix(seen.Header.Get(SignatureHeader), "sha256=") || seen.Header.Get(SignatureKIDHeader) != "whk_1" || string(body) != `{"a":1}` {
		t.Fatalf("signature headers = %v body = %q", seen.Header, body)
	}
}

func TestRequestHeaderAllowlist(t *testing.T) {
	for name, ok := range map[string]bool{
		"Accept": true, "content-type": true, "Idempotency-Key": true, "X-Custom": true,
		"Authorization": false, "Host": false, "Cookie": false, "X-Corbie-Signature": false, "X-Corbie-Listener": false,
		"Transfer-Encoding": false, "bad name": false,
	} {
		if err := ValidateRequestHeader(name, "v"); (err == nil) != ok {
			t.Errorf("ValidateRequestHeader(%q) = %v, want allowed=%v", name, err, ok)
		}
	}
	if err := ValidateRequestHeader("X-A", "a\r\nInjected: 1"); err == nil {
		t.Error("CRLF header value accepted")
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://169.254.169.254/latest", http.StatusFound)
	})
	response := client.Caller(uuid.New(), uuid.New(), uuid.New()).Call(context.Background(), request())
	if response.Status != http.StatusFound {
		t.Fatalf("response = %+v, want the redirect returned unfollowed", response)
	}
}

func TestBreakerOpensAfterFailures(t *testing.T) {
	calls := 0
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	caller := client.Caller(uuid.New(), uuid.New(), uuid.New())
	for range BreakerFailures {
		caller.Call(context.Background(), request())
	}
	response := caller.Call(context.Background(), request())
	if response.Err != "circuit open" || calls != BreakerFailures {
		t.Fatalf("response = %+v after %d calls, want an open breaker", response, calls)
	}
}

func TestTimeoutIsAValue(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	})
	req := request()
	req.Timeout = 20 * time.Millisecond
	if response := client.Caller(uuid.New(), uuid.New(), uuid.New()).Call(context.Background(), req); response.Err != "timeout" {
		t.Fatalf("response = %+v", response)
	}
}

func TestUnavailableEndpointAndMethod(t *testing.T) {
	client := New(Options{Resolver: staticResolver{err: errors.New("inactive")}})
	if response := client.Caller(uuid.New(), uuid.New(), uuid.New()).Call(context.Background(), request()); response.Err != "endpoint is unavailable" {
		t.Fatalf("response = %+v", response)
	}
	req := request()
	req.Method = "CONNECT"
	if response := client.Caller(uuid.New(), uuid.New(), uuid.New()).Call(context.Background(), req); !strings.Contains(response.Err, "not allowed") {
		t.Fatalf("response = %+v", response)
	}
}

// Invalid request header values come from message data, so they are an
// r.error value the script branches on, never a fault.
func TestInvalidRequestHeaderIsAResponseError(t *testing.T) {
	client := New(Options{Resolver: staticResolver{err: errors.New("inactive")}})
	req := request()
	req.Headers = map[string]string{"X-Trace": "bad\r\nInjected: 1"}
	response := client.Caller(uuid.New(), uuid.New(), uuid.New()).Call(context.Background(), req)
	if response.Err == "" || response.Status != 0 || !strings.Contains(response.Err, "line breaks") {
		t.Fatalf("response = %+v, want a header validation error", response)
	}
}

// A credentialed endpoint is a third-party API (for example a hosted
// classifier): the call carries the stored credential and the script's
// headers, and nothing that identifies or signs for Corbie.
func TestCredentialedEndpointSendsCredentialInsteadOfSignature(t *testing.T) {
	var seen *http.Request
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	client := New(Options{
		Resolver: staticResolver{endpoint: Endpoint{Ref: "risk", URL: server.URL + "/v1/systemone", SigningKID: "whk_1", Secret: "whsec_test",
			CredentialHeader: "Authorization", CredentialValue: "Bearer sk-123"}},
		Transport: server.Client().Transport,
	})
	if response := client.Caller(uuid.New(), uuid.New(), uuid.New()).Call(context.Background(), request()); response.Err != "" {
		t.Fatalf("response = %+v", response)
	}
	if seen.Header.Get("Authorization") != "Bearer sk-123" || seen.Header.Get("X-Trace") != "t1" {
		t.Fatalf("headers = %v, want the credential and the script's headers", seen.Header)
	}
	for _, name := range []string{SignatureHeader, SignatureKIDHeader, TimestampHeader, RequestIDHeader, ListenerHeader, RevisionHeader} {
		if seen.Header.Get(name) != "" {
			t.Fatalf("%s = %q, want no Corbie headers on a third-party call", name, seen.Header.Get(name))
		}
	}
}

// The script cannot replace a credential sent in an X- header it may set.
func TestCredentialOverridesAScriptHeaderOfTheSameName(t *testing.T) {
	var seen *http.Request
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = r }))
	t.Cleanup(server.Close)
	client := New(Options{
		Resolver:  staticResolver{endpoint: Endpoint{Ref: "risk", URL: server.URL, CredentialHeader: "X-Api-Key", CredentialValue: "stored"}},
		Transport: server.Client().Transport,
	})
	req := request()
	req.Headers = map[string]string{"x-api-key": "from-script"}
	if response := client.Caller(uuid.New(), uuid.New(), uuid.New()).Call(context.Background(), req); response.Err != "" {
		t.Fatalf("response = %+v", response)
	}
	if got := seen.Header.Values("X-Api-Key"); len(got) != 1 || got[0] != "stored" {
		t.Fatalf("X-Api-Key = %v, want only the stored credential", got)
	}
}

func TestValidateCredentialHeader(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		ok          bool
	}{
		{"Authorization", "Bearer sk-123", true},
		{"X-API-Key", "k", true},
		{"authorization", "Basic dXNlcjpwYXNz", true},
		{"Cookie", "a=b", false},
		{"Host", "evil.example", false},
		{"api-key", "k", false},
		{"X-Corbie-Signature", "k", false},
		{"X-Corbie-Score", "k", false},
		{"Authorization", "Bearer a\r\nX-Injected: 1", false},
		{"Authorization", " ", false},
		{"Authorization", strings.Repeat("k", MaxCredentialValueBytes+1), false},
		{"Bad Name", "k", false},
	} {
		if err := ValidateCredentialHeader(tc.name, tc.value); (err == nil) != tc.ok {
			t.Errorf("ValidateCredentialHeader(%q, %.20q) = %v, want ok=%v", tc.name, tc.value, err, tc.ok)
		}
	}
}
