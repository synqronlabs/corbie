package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api/gen"
)

const domainID = "0190f8a2-0000-7000-8000-000000000001"

// holds is a HoldReader over a fixed set of held slugs.
type holds struct {
	held map[string]bool
	err  error
	read []string
}

func (h *holds) TenantAccessHeldBySlug(_ context.Context, slug string) (bool, error) {
	h.read = append(h.read, slug)
	return h.held[slug], h.err
}

// acceptAll stands in for identity, which T20 builds: every bearer token is valid.
type acceptAll struct{}

func (acceptAll) HandleBearerAuth(ctx context.Context, _ gen.OperationName, _ gen.BearerAuth) (context.Context, error) {
	return ctx, nil
}

func newTestHandler(t *testing.T, h *holds, security gen.SecurityHandler, mounts ...Mount) http.Handler {
	t.Helper()
	handler, err := New(Options{Logger: slog.New(slog.DiscardHandler), Holds: h, Security: security, Mounts: mounts})
	require.NoError(t, err)
	return handler
}

// serve sends one request with a bearer token and returns the status and the problem code, if any.
func serve(t *testing.T, handler http.Handler, method, target, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/problem+json") {
		return rec.Code, ""
	}
	var problem gen.Problem
	require.NoError(t, problem.UnmarshalJSON(rec.Body.Bytes()), rec.Body.String())
	return rec.Code, problem.Code
}

func TestNewRequiresItsDependencies(t *testing.T) {
	_, err := New(Options{Holds: &holds{}})
	require.Error(t, err)
	_, err = New(Options{Logger: slog.New(slog.DiscardHandler)})
	require.Error(t, err)
	_, err = New(Options{Logger: slog.New(slog.DiscardHandler), Holds: &holds{}, Mounts: []Mount{{Pattern: "/hosted/"}}})
	require.Error(t, err)
}

func TestProbesAnswer(t *testing.T) {
	handler := newTestHandler(t, &holds{}, nil)
	status, _ := serve(t, handler, http.MethodGet, "/healthz", "")
	assert.Equal(t, http.StatusOK, status)
	status, _ = serve(t, handler, http.MethodGet, "/readyz", "")
	assert.Equal(t, http.StatusOK, status)
}

func TestWithoutIdentityEveryAuthenticatedOperationIsRefused(t *testing.T) {
	h := &holds{held: map[string]bool{"acme": true}}
	handler := newTestHandler(t, h, nil)

	status, code := serve(t, handler, http.MethodGet, "/v1/tenants/acme/domains", "")
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, "authentication_required", code)

	status, code = serve(t, handler, http.MethodDelete, "/v1/tenants/acme/domains/"+domainID, "")
	assert.Equal(t, http.StatusUnauthorized, status, "authentication comes before the hold check")
	assert.Equal(t, "authentication_required", code)
	assert.Empty(t, h.read, "an unauthenticated caller learns nothing about a workspace's holds")
}

func TestAHeldWorkspaceRefusesWritesAndKeepsReads(t *testing.T) {
	h := &holds{held: map[string]bool{"acme": true}}
	handler := newTestHandler(t, h, acceptAll{})

	status, code := serve(t, handler, http.MethodDelete, "/v1/tenants/acme/domains/"+domainID, "")
	assert.Equal(t, http.StatusLocked, status)
	assert.Equal(t, "tenant_held", code)

	status, code = serve(t, handler, http.MethodGet, "/v1/tenants/acme/domains", "")
	assert.Equal(t, http.StatusNotImplemented, status, "a read reaches the operation")
	assert.Equal(t, "not_implemented", code)

	status, _ = serve(t, handler, http.MethodDelete, "/v1/platform/tenants/acme/guardrail-overrides", "")
	assert.Equal(t, http.StatusNotImplemented, status, "a platform operation is not held, so an operator can act")

	status, _ = serve(t, handler, http.MethodDelete, "/v1/tenants/other/domains/"+domainID, "")
	assert.Equal(t, http.StatusNotImplemented, status, "another workspace's write reaches the operation")
}

func TestAnUnreadableHoldFailsClosed(t *testing.T) {
	handler := newTestHandler(t, &holds{err: errors.New("connection refused")}, acceptAll{})
	status, code := serve(t, handler, http.MethodDelete, "/v1/tenants/acme/domains/"+domainID, "")
	assert.Equal(t, http.StatusServiceUnavailable, status)
	assert.Equal(t, "hold_check_unavailable", code)
}

func TestAMountHasItsOwnChain(t *testing.T) {
	h := &holds{held: map[string]bool{"acme": true}}
	hosted := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	panics := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })
	handler := newTestHandler(t, h, acceptAll{},
		Mount{Pattern: "/cloud/v1/tenants/{slug}/hosted", Handler: hosted},
		Mount{Pattern: "/cloud/v1/panics", Handler: panics})

	status, _ := serve(t, handler, http.MethodPost, "/cloud/v1/tenants/acme/hosted", "")
	assert.Equal(t, http.StatusNoContent, status, "a held workspace can still reach a mounted route")
	assert.Empty(t, h.read)

	status, code := serve(t, handler, http.MethodPost, "/cloud/v1/panics", "")
	assert.Equal(t, http.StatusInternalServerError, status, "a panic becomes a problem, not a dropped connection")
	assert.Equal(t, "internal_error", code)
}

func TestWritesAreBoundedAndUnknownRoutesAreProblems(t *testing.T) {
	handler := newTestHandler(t, &holds{}, acceptAll{})

	status, code := serve(t, handler, http.MethodPost, "/v1/tenants/acme/domains", `{"domain_name":"`+strings.Repeat("a", 3<<20)+`"}`)
	assert.Equal(t, http.StatusRequestEntityTooLarge, status)
	assert.Equal(t, "request_too_large", code)

	status, code = serve(t, handler, http.MethodGet, "/v1/nothing-here", "")
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "route_not_found", code)
}

// ogen names each Handler method after its operationId with the first letter raised, so the
// generated interface lists every operation the server routes.
func TestEveryGeneratedOperationHasAPolicy(t *testing.T) {
	handlerType := reflect.TypeFor[gen.Handler]()
	require.Positive(t, handlerType.NumMethod())
	operations := make(map[string]bool, handlerType.NumMethod())
	for i := range handlerType.NumMethod() {
		name := handlerType.Method(i).Name
		operations[strings.ToLower(name[:1])+name[1:]] = true
	}
	for operationID := range operations {
		_, ok := gen.OperationPolicies[operationID]
		assert.True(t, ok, "operation %s has no policy", operationID)
	}
	for operationID := range gen.OperationPolicies {
		assert.True(t, operations[operationID], "policy %s names no generated operation", operationID)
	}
}
