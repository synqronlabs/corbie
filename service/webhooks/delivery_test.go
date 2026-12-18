// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/routing/httpcall"
)

var testNow = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

func testEvent() event {
	return event{id: "task-1", kind: "accepted", listenerID: "listener-1", body: []byte(`{"task_id":"task-1"}`)}
}

// captured is a request the test server received.
type captured struct {
	header http.Header
	host   string
	target string
	body   []byte
}

func receiver(t *testing.T, status int, header http.Header) (*httptest.Server, chan captured) {
	t.Helper()
	got := make(chan captured, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- captured{header: r.Header.Clone(), host: r.Host, target: r.URL.RequestURI(), body: body}
		for k, v := range header {
			w.Header()[k] = v
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return server, got
}

func TestPostSignsTheEventAsPublished(t *testing.T) {
	server, got := receiver(t, http.StatusNoContent, nil)
	target := endpoint{url: server.URL + "/hooks?x=1", signingKID: "k1", secret: "s3cret"}
	ev := testEvent()

	res := post(context.Background(), server.Client(), target, ev, testNow)

	require.True(t, res.delivered)
	req := <-got
	assert.Equal(t, ev.body, req.body, "the body is the event exactly as published")
	assert.Equal(t, "application/json", req.header.Get("Content-Type"))
	assert.Equal(t, "accepted", req.header.Get(EventHeader))
	assert.Equal(t, "listener-1", req.header.Get(httpcall.ListenerHeader))
	assert.Equal(t, "task-1", req.header.Get(httpcall.RequestIDHeader))
	assert.Equal(t, "k1", req.header.Get(httpcall.SignatureKIDHeader))

	bodyHash := sha256.Sum256(ev.body)
	canonical := strings.Join([]string{
		strconv.FormatInt(testNow.Unix(), 10), "task-1", http.MethodPost, req.host, req.target, hex.EncodeToString(bodyHash[:]),
	}, "\n")
	mac := hmac.New(sha256.New, []byte("s3cret"))
	_, _ = mac.Write([]byte(canonical))
	assert.Equal(t, "sha256="+hex.EncodeToString(mac.Sum(nil)), req.header.Get(httpcall.SignatureHeader))
}

func TestPostSendsTheCredentialInsteadOfASignature(t *testing.T) {
	server, got := receiver(t, http.StatusOK, nil)
	target := endpoint{url: server.URL, signingKID: "k1", secret: "s3cret", credentialHeader: "Authorization", credentialValue: "Bearer abc"}

	res := post(context.Background(), server.Client(), target, testEvent(), testNow)

	require.True(t, res.delivered)
	req := <-got
	assert.Equal(t, "Bearer abc", req.header.Get("Authorization"))
	assert.Equal(t, "task-1", req.header.Get(httpcall.RequestIDHeader))
	assert.Equal(t, "accepted", req.header.Get(EventHeader))
	assert.Equal(t, "listener-1", req.header.Get(httpcall.ListenerHeader))
	assert.Empty(t, req.header.Get(httpcall.SignatureHeader))
}

func TestPostRetriesEverythingButSuccess(t *testing.T) {
	for _, status := range []int{
		http.StatusMovedPermanently, http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound,
		http.StatusGone, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable,
	} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			server, _ := receiver(t, status, http.Header{"Location": {"https://elsewhere.example/"}})
			client := guardedClientForTest(server.Client())

			res := post(context.Background(), client, endpoint{url: server.URL, signingKID: "k", secret: "s"}, testEvent(), testNow)

			assert.False(t, res.delivered)
			assert.Equal(t, status, res.status)
		})
	}
}

// guardedClientForTest is the test server's client with the service's redirect policy.
func guardedClientForTest(client *http.Client) *http.Client {
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client
}

func TestPostHonorsRetryAfter(t *testing.T) {
	server, _ := receiver(t, http.StatusTooManyRequests, http.Header{"Retry-After": {"90"}})
	res := post(context.Background(), server.Client(), endpoint{url: server.URL, signingKID: "k", secret: "s"}, testEvent(), testNow)
	assert.Equal(t, 90*time.Second, res.retryAfter)
}

func TestPostTransportFailureIsRetried(t *testing.T) {
	server, _ := receiver(t, http.StatusOK, nil)
	url := server.URL
	server.Close()
	res := post(context.Background(), http.DefaultClient, endpoint{url: url, signingKID: "k", secret: "s"}, testEvent(), testNow)
	assert.False(t, res.delivered)
	assert.Equal(t, "transport error", res.reason)
}

func TestParseRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{"", 0, true},
		{"soon", 0, false},
		{"-5", 0, true},
		{"30", 30 * time.Second, true},
		{"86400", maxRetryAfter, true},
		{testNow.Add(2 * time.Minute).Format(http.TimeFormat), 2 * time.Minute, true},
	} {
		got, ok := parseRetryAfter(tc.value, testNow)
		assert.Equal(t, tc.want, got, tc.value)
		assert.Equal(t, tc.ok, ok, tc.value)
	}
}

func TestRetryDelayGrowsAndThenHolds(t *testing.T) {
	assert.Equal(t, 10*time.Second, retryDelay(0))
	assert.Equal(t, 10*time.Second, retryDelay(1))
	assert.Equal(t, 30*time.Second, retryDelay(2))
	assert.Equal(t, time.Hour, retryDelay(6))
	assert.Equal(t, time.Hour, retryDelay(500))
}

func TestBreakerPausesAfterConsecutiveFailures(t *testing.T) {
	var b breaker
	for range breakerFailures - 1 {
		assert.False(t, b.failure())
	}
	assert.Zero(t, b.pause())
	assert.True(t, b.failure(), "the threshold failure opens the breaker")
	assert.Equal(t, breakerPauseMin, b.pause())
	assert.Equal(t, 2*breakerPauseMin, b.pause())
	for range 10 {
		b.pause()
	}
	assert.Equal(t, breakerPauseMax, b.pause())
	b.success()
	assert.Zero(t, b.pause())
}

func TestPostTransportFailureCarriesARedactedCause(t *testing.T) {
	server, _ := receiver(t, http.StatusOK, nil)
	target := strings.Replace(server.URL, "http://", "http://user:pass-secret@", 1) + "/hooks/path-secret?token=query-secret"
	server.Close()

	res := post(context.Background(), http.DefaultClient, endpoint{url: target, signingKID: "k", secret: "s"}, testEvent(), testNow)

	assert.Equal(t, "transport error", res.reason, "the stable reason is unchanged")
	assert.Contains(t, res.cause, strings.TrimPrefix(server.URL, "http://"), "the cause names the host")
	assert.LessOrEqual(t, len(res.cause), httpcall.MaxLoggedErrorBytes)
	for _, secret := range []string{"pass-secret", "path-secret", "query-secret"} {
		assert.NotContains(t, res.cause, secret)
	}
}

func TestPostNotesAnUnreadableRetryAfter(t *testing.T) {
	server, _ := receiver(t, http.StatusServiceUnavailable, http.Header{"Retry-After": {"soon"}})

	res := post(context.Background(), server.Client(), endpoint{url: server.URL, signingKID: "k", secret: "s"}, testEvent(), testNow)

	assert.Equal(t, "status 503", res.reason)
	assert.Equal(t, time.Duration(0), res.retryAfter, "the retry schedule applies")
	assert.Contains(t, res.cause, "Retry-After")
	assert.NotContains(t, res.cause, "soon", "the header's value is not logged")
}

func TestPostInvalidCredentialCarriesTheCauseWithoutTheValue(t *testing.T) {
	target := endpoint{url: "https://hooks.example/", credentialHeader: "Authorization", credentialValue: "Bearer value-secret\n"}

	res := post(context.Background(), http.DefaultClient, target, testEvent(), testNow)

	assert.Equal(t, "endpoint credential is invalid", res.reason)
	assert.NotEmpty(t, res.cause)
	assert.NotContains(t, res.cause, "value-secret")
}
