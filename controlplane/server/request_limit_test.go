// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	rootlimit "corbie.sh/ratelimit"
)

func TestLimitEndpointRefusesPastTheBurst(t *testing.T) {
	limiter := rootlimit.NewMemoryLimiter(0)
	handler := LimitEndpoint(limiter, "oauth", 6, 1)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	first := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/device_authorization", nil)
	first.RemoteAddr = "192.0.2.10:1234"
	firstResponse := httptest.NewRecorder()
	handler.ServeHTTP(firstResponse, first)
	require.Equal(t, http.StatusNoContent, firstResponse.Code)

	second := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/device_authorization", nil)
	second.RemoteAddr = "192.0.2.10:5678"
	secondResponse := httptest.NewRecorder()
	handler.ServeHTTP(secondResponse, second)
	assert.Equal(t, http.StatusTooManyRequests, secondResponse.Code)
	assert.Equal(t, "application/problem+json", secondResponse.Header().Get("Content-Type"))
	assert.NotEmpty(t, secondResponse.Header().Get("Retry-After"))

	other := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/device_authorization", nil)
	other.RemoteAddr = "192.0.2.11:1234"
	otherResponse := httptest.NewRecorder()
	handler.ServeHTTP(otherResponse, other)
	assert.Equal(t, http.StatusNoContent, otherResponse.Code, "another address has its own bucket")
}

func TestLimitEndpointByClientSharesOneBucketPerClient(t *testing.T) {
	limiter := rootlimit.NewMemoryLimiter(0)
	handler := LimitEndpointByClient(limiter, 6, 1)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	request := func(clientID string) *httptest.ResponseRecorder {
		body := strings.NewReader(url.Values{"client_id": {clientID}}.Encode())
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/token", body)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	require.Equal(t, http.StatusNoContent, request("client-a").Code)
	assert.Equal(t, http.StatusTooManyRequests, request("client-a").Code, "the same client shares its bucket")
	assert.Equal(t, http.StatusNoContent, request("client-b").Code, "another client has its own bucket")
	assert.Equal(t, http.StatusNoContent, request("").Code, "a request without a client id is left to the address limit")
}

func TestClientAddressPrefersTheForwardedAddress(t *testing.T) {
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	request.RemoteAddr = "10.0.0.2:1234"
	request.Header.Set("X-Forwarded-For", "203.0.113.7, 10.0.0.1")
	assert.Equal(t, "203.0.113.7", clientAddress(request))

	request.Header.Del("X-Forwarded-For")
	assert.Equal(t, "10.0.0.2", clientAddress(request))
}
