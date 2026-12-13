// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClassifyRecordsTheMatchedOperation(t *testing.T) {
	server := newTestServer(t, newTestErrors(t, &bytes.Buffer{}), allowAll{})
	var got Route
	handler := Classify(server, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var ok bool
		got, ok = RouteFromContext(r.Context())
		require.True(t, ok)
	}))

	domainID := "0190f8a2-0000-7000-8000-000000000001"
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/tenants/acme/domains/"+domainID, nil))
	assert.True(t, got.Matched)
	assert.NotEmpty(t, got.OperationID)
	assert.Equal(t, "/v1/tenants/{slug}/domains/{domain_id}", got.Pattern)
	assert.Equal(t, map[string]string{"slug": "acme", "domain_id": domainID}, got.PathValues)

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/unknown", nil))
	assert.False(t, got.Matched)
	assert.Empty(t, got.OperationID)
	assert.Equal(t, "/v1", got.Pattern)
}

func TestPathValuesNamesArgumentsInOrder(t *testing.T) {
	assert.Equal(t,
		map[string]string{"slug": "acme", "set_ref": "vip", "email_address": "a@example.com"},
		PathValues("/v1/tenants/{slug}/recipient-sets/{set_ref}/members/{email_address}", []string{"acme", "vip", "a@example.com"}))
	assert.Empty(t, PathValues("/v1/tenants", nil))
	assert.Equal(t, map[string]string{"slug": "acme"}, PathValues("/v1/tenants/{slug}/x/{id}", []string{"acme"}),
		"a missing argument is not invented")
}

func TestLimitBodyStopsReadingAtTheLimit(t *testing.T) {
	var readErr error
	handler := LimitBody(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, readErr = io.ReadAll(r.Body)
	}))

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(strings.Repeat("a", requestBodyLimit))))
	require.NoError(t, readErr, "a body at the limit is read whole")

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(strings.Repeat("a", requestBodyLimit+1))))
	var tooLarge *http.MaxBytesError
	require.ErrorAs(t, readErr, &tooLarge)
}
