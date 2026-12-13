// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ogen-go/ogen/ogenerrors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api/gen"
)

// allowAll is a security handler for tests that exercise routing, not authentication.
type allowAll struct{}

func (allowAll) HandleBearerAuth(ctx context.Context, _ gen.OperationName, _ gen.BearerAuth) (context.Context, error) {
	return ctx, nil
}

// denyAll fails every bearer check, as an unauthenticated request does.
type denyAll struct{}

func (denyAll) HandleBearerAuth(context.Context, gen.OperationName, gen.BearerAuth) (context.Context, error) {
	return nil, errors.New("no valid bearer token")
}

func newTestServer(t *testing.T, e *Errors, sec gen.SecurityHandler) *gen.Server {
	t.Helper()
	server, err := gen.NewServer(gen.UnimplementedHandler{}, sec, e.ServerOptions()...)
	require.NoError(t, err)
	return server
}

// decodeProblem checks a problem response's headers and returns its body.
func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) gen.Problem {
	t.Helper()
	assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
	var problem gen.Problem
	require.NoError(t, problem.UnmarshalJSON(rec.Body.Bytes()), rec.Body.String())
	assert.Equal(t, rec.Code, problem.Status, "the body's status equals the response's")
	assert.True(t, strings.HasPrefix(problem.Type, "urn:corbie:problem:"))
	return problem
}

func TestUnknownRouteIsAProblem(t *testing.T) {
	server := newTestServer(t, newTestErrors(t, &bytes.Buffer{}), allowAll{})
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/nothing-here", nil))

	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "route_not_found", decodeProblem(t, rec).Code)
}

func TestMissingMethodIsAProblemAndPreflightIsNot(t *testing.T) {
	server := newTestServer(t, newTestErrors(t, &bytes.Buffer{}), allowAll{})

	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/v1/tenants/acme/domains", nil))
	require.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	assert.Equal(t, "method_not_allowed", decodeProblem(t, rec).Code)
	assert.Contains(t, rec.Header().Get("Allow"), "GET")

	preflight := httptest.NewRecorder()
	server.ServeHTTP(preflight, httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "/v1/tenants/acme/domains", nil))
	assert.Equal(t, http.StatusNoContent, preflight.Code)
	assert.Empty(t, preflight.Body.String())
}

// authorized is a request with a bearer token, which the contract requires of every operation.
func authorized(t *testing.T, method, target string) *http.Request {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, nil)
	req.Header.Set("Authorization", "Bearer test")
	return req
}

func TestUnimplementedOperationIsAProblem(t *testing.T) {
	server := newTestServer(t, newTestErrors(t, &bytes.Buffer{}), allowAll{})
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, authorized(t, http.MethodGet, "/v1/tenants/acme/domains"))

	require.Equal(t, http.StatusNotImplemented, rec.Code)
	assert.Equal(t, "not_implemented", decodeProblem(t, rec).Code)
}

func TestMalformedParametersAreProblems(t *testing.T) {
	server := newTestServer(t, newTestErrors(t, &bytes.Buffer{}), allowAll{})
	cases := map[string]struct {
		query string
		code  string
	}{
		"page size not a number":  {"page_size=many", "invalid_request"},
		"page size over the max":  {"page_size=501", "invalid_request"},
		"page token over the max": {"page_token=" + strings.Repeat("a", 2049), "invalid_page_token"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, authorized(t, http.MethodGet, "/v1/tenants/acme/domains?"+tc.query))
			require.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Equal(t, tc.code, decodeProblem(t, rec).Code)
		})
	}
}

func TestFailedAuthenticationIsAProblemWithAChallenge(t *testing.T) {
	server := newTestServer(t, newTestErrors(t, &bytes.Buffer{}), denyAll{})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/tenants/acme/domains", nil)
	req.Header.Set("Authorization", "Bearer nope")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	require.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, "authentication_required", decodeProblem(t, rec).Code)
	assert.Equal(t, `Bearer realm="control-plane"`, rec.Header().Get("WWW-Authenticate"))
}

func TestOgenErrorsMapToTheirProblems(t *testing.T) {
	e := newTestErrors(t, &bytes.Buffer{})
	cases := map[string]struct {
		err    error
		status int
		code   string
	}{
		"oversized body": {&http.MaxBytesError{Limit: requestBodyLimit}, http.StatusRequestEntityTooLarge, "request_too_large"},
		"security":       {&ogenerrors.SecurityError{Security: "BearerAuth", Err: errors.New("no token")}, http.StatusUnauthorized, "authentication_required"},
		"mapped error":   {errDomainNotFound, http.StatusNotFound, "domain_not_found"},
		"internal":       {errors.New("boom"), http.StatusInternalServerError, "internal_error"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			e.handleError(context.Background(), rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/x", nil), tc.err)
			require.Equal(t, tc.status, rec.Code)
			assert.Equal(t, tc.code, decodeProblem(t, rec).Code)
		})
	}
}

func TestWriteSendsTraceAndRetryAfter(t *testing.T) {
	e := newTestErrors(t, &bytes.Buffer{})
	ctx, traceID := tracedContext(t)
	rec := httptest.NewRecorder()
	e.write(rec, ctx, failure{
		status:     http.StatusServiceUnavailable,
		problem:    NewProblem(ctx, http.StatusServiceUnavailable, "rate_limit_unavailable", ""),
		retryAfter: "5",
	})

	assert.Equal(t, traceID, rec.Header().Get("X-Trace-ID"))
	assert.Equal(t, "5", rec.Header().Get("Retry-After"))
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, traceID, body["trace_id"])
}

func TestMiddlewareWritesTheSameProblems(t *testing.T) {
	e := newTestErrors(t, &bytes.Buffer{})

	rec := httptest.NewRecorder()
	e.WriteError(rec, context.Background(), ErrTenantHeld)
	require.Equal(t, http.StatusLocked, rec.Code)
	assert.Equal(t, "tenant_held", decodeProblem(t, rec).Code)

	rec = httptest.NewRecorder()
	e.WriteProblem(rec, context.Background(), http.StatusServiceUnavailable, "hold_check_unavailable", "try again")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "hold_check_unavailable", decodeProblem(t, rec).Code)
}
