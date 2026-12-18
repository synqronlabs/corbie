// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"

	"corbie.sh/controlplane/api/gen"
	"corbie.sh/identity"
	"corbie.sh/ratelimit"
)

var (
	errDomainNotFound = errors.New("domain not found")
	errDomainClaimed  = errors.New("domain already claimed")
	errDNSUnavailable = errors.New("dns provider unavailable")
)

func newTestErrors(t *testing.T, logs *bytes.Buffer) *Errors {
	t.Helper()
	e, err := NewErrors(slog.New(slog.NewTextHandler(logs, nil)), []Mapping{
		{Err: errDomainNotFound, Status: http.StatusNotFound, Code: "domain_not_found", Detail: "domain not found"},
		{Err: errDomainClaimed, Status: http.StatusConflict, Code: "domain_already_claimed", Detail: "the domain is claimed by another workspace"},
		{Err: errDNSUnavailable, Status: http.StatusServiceUnavailable, Code: "dns_unavailable", Detail: "DNS is unavailable"},
	})
	require.NoError(t, err)
	return e
}

func tracedContext(t *testing.T) (context.Context, string) {
	t.Helper()
	traceID, err := trace.TraceIDFromHex("0123456789abcdef0123456789abcdef")
	require.NoError(t, err)
	spanID, err := trace.SpanIDFromHex("0123456789abcdef")
	require.NoError(t, err)
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled})
	return trace.ContextWithSpanContext(context.Background(), sc), traceID.String()
}

func TestAMappedErrorCanCarryItsOwnDetail(t *testing.T) {
	e := newTestErrors(t, &bytes.Buffer{})
	f := e.failure(context.Background(), WithDetail(errDomainNotFound, "domain %q is not onboarded", "mail.example.com"))
	assert.Equal(t, http.StatusNotFound, f.status)
	assert.Equal(t, "domain_not_found", f.problem.Code)
	assert.Equal(t, "domain \"mail.example.com\" is not onboarded", f.problem.Detail.Value)
}

func TestNewProblemCarriesTypeTitleAndTrace(t *testing.T) {
	ctx, traceID := tracedContext(t)
	problem := NewProblem(ctx, http.StatusConflict, "domain_already_claimed", "  claimed  ")

	assert.Equal(t, "urn:corbie:problem:domain_already_claimed", problem.Type)
	assert.Equal(t, "Conflict", problem.Title)
	assert.Equal(t, http.StatusConflict, problem.Status)
	assert.Equal(t, gen.NewOptString("claimed"), problem.Detail)
	assert.Equal(t, gen.NewOptString(traceID), problem.TraceID)

	blank := NewProblem(context.Background(), http.StatusBadRequest, "invalid_request", " ")
	assert.False(t, blank.Detail.Set, "a blank detail is omitted")
	assert.False(t, blank.TraceID.Set, "a request without a trace has no trace_id")
}

func TestNewErrorsRejectsAnInvalidTable(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	cases := map[string][]Mapping{
		"no error":       {{Status: 404, Code: "x"}},
		"not an error":   {{Err: errDomainNotFound, Status: 200, Code: "x"}},
		"bad code":       {{Err: errDomainNotFound, Status: 404, Code: "Not-Found"}},
		"mapped twice":   {{Err: errDomainNotFound, Status: 404, Code: "a"}, {Err: errDomainNotFound, Status: 409, Code: "b"}},
		"status too big": {{Err: errDomainNotFound, Status: 600, Code: "x"}},
	}
	for name, table := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := NewErrors(logger, table)
			require.Error(t, err)
		})
	}
	_, err := NewErrors(nil)
	require.Error(t, err, "a logger is required")
}

func TestFailMapsATableErrorToTheDeclaredType(t *testing.T) {
	var logs bytes.Buffer
	e := newTestErrors(t, &logs)
	ctx, traceID := tracedContext(t)

	res := Fail[gen.CreateListenerCredentialRes](ctx, e, fmt.Errorf("load: %w", errDomainNotFound))

	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "domain_not_found", notFound.Response.Code)
	assert.Equal(t, http.StatusNotFound, notFound.Response.Status, "the body's status equals the response's")
	assert.Equal(t, gen.NewOptString(traceID), notFound.XTraceID)
	assert.Empty(t, logs.String(), "a mapped error is not logged")
}

func TestFailLogsAMappedServerError(t *testing.T) {
	var logs bytes.Buffer
	e := newTestErrors(t, &logs)
	ctx, traceID := tracedContext(t)
	ctx = WithRoute(ctx, Route{OperationID: "createDomain", Pattern: "/v1/tenants/{slug}/domains", Matched: true})
	tenantID, userID := uuid.New(), uuid.New()
	ctx = identity.WithPrincipal(ctx, identity.Principal{Kind: identity.Human, UserID: userID, TenantID: tenantID})

	f := e.failure(ctx, fmt.Errorf("provision: lookup resolver 10.0.0.53: %w", errDNSUnavailable))

	assert.Equal(t, http.StatusServiceUnavailable, f.status)
	assert.Equal(t, "DNS is unavailable", f.problem.Detail.Value, "the caller sees only the mapped detail")
	out := logs.String()
	assert.Contains(t, out, "level=ERROR")
	assert.Contains(t, out, "resolver 10.0.0.53", "the cause is logged for the operator")
	assert.Contains(t, out, "status=503")
	assert.Contains(t, out, "code=dns_unavailable")
	assert.Contains(t, out, "trace_id="+traceID)
	assert.Contains(t, out, "operation=createDomain")
	assert.Contains(t, out, "tenant_id="+tenantID.String())
	assert.Contains(t, out, "principal=user:"+userID.String())
}

func TestFailDoesNotLogAMappedClientError(t *testing.T) {
	var logs bytes.Buffer
	e := newTestErrors(t, &logs)

	f := e.failure(context.Background(), errDomainClaimed)

	assert.Equal(t, http.StatusConflict, f.status)
	assert.Empty(t, logs.String())
}

func TestFailAnswers500WhenTheOperationDoesNotDeclareTheStatus(t *testing.T) {
	var logs bytes.Buffer
	e := newTestErrors(t, &logs)

	res := Fail[gen.GetDomainRes](context.Background(), e, errDomainClaimed)

	internal, ok := res.(*gen.InternalServerErrorHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "internal_error", internal.Response.Code)
	assert.Contains(t, logs.String(), "does not declare the problem's status")
}

func TestFailHidesAnUnmappedError(t *testing.T) {
	var logs bytes.Buffer
	e := newTestErrors(t, &logs)

	res := Fail[gen.CreateListenerCredentialRes](context.Background(), e, errors.New("pq: relation secret_table missing"))

	internal, ok := res.(*gen.InternalServerErrorHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "the control plane could not complete the request", internal.Response.Detail.Value)
	assert.NotContains(t, internal.Response.Detail.Value, "secret_table")
	assert.Contains(t, logs.String(), "secret_table", "the cause is logged for the operator")
}

func TestFailMapsTheBuiltInKinds(t *testing.T) {
	e := newTestErrors(t, &bytes.Buffer{})
	ctx := context.Background()

	invalid := Fail[gen.CreateListenerCredentialRes](ctx, e, Invalid("the request is invalid",
		FieldError{Pointer: "/display_name", Code: "required", Detail: "display_name is required"}))
	unprocessable, ok := invalid.(*gen.UnprocessableContentHeaders)
	require.True(t, ok, "got %T", invalid)
	assert.Equal(t, "validation_failed", unprocessable.Response.Code)
	require.Len(t, unprocessable.Response.Errors, 1)
	assert.Equal(t, gen.NewOptString("/display_name"), unprocessable.Response.Errors[0].Pointer)

	held := Fail[gen.CreateDomainRes](ctx, e, fmt.Errorf("create domain: %w", ErrTenantHeld))
	locked, ok := held.(*gen.LockedHeaders)
	require.True(t, ok, "got %T", held)
	assert.Equal(t, "tenant_held", locked.Response.Code)
	assert.Equal(t, http.StatusLocked, locked.Response.Status)

	page := Fail[gen.CreateListenerCredentialRes](ctx, e, ErrInvalidPageToken)
	badRequest, ok := page.(*gen.BadRequestHeaders)
	require.True(t, ok, "got %T", page)
	assert.Equal(t, "invalid_page_token", badRequest.Response.Code)

	limited := Fail[gen.CreateListenerCredentialRes](ctx, e, &ratelimit.Error{RetryAfter: 1500 * time.Millisecond})
	tooMany, ok := limited.(*gen.TooManyRequestsHeaders)
	require.True(t, ok, "got %T", limited)
	assert.Equal(t, "rate_limited", tooMany.Response.Code)
	assert.Equal(t, gen.NewOptString("2"), tooMany.RetryAfter, "Retry-After rounds up to whole seconds")
}

func TestUnauthorizedCarriesTheBearerChallenge(t *testing.T) {
	f := failure{status: http.StatusUnauthorized, problem: NewProblem(context.Background(), http.StatusUnauthorized, "authentication_required", "")}
	unauthorized, ok := f.response(context.Background()).(*gen.UnauthorizedHeaders)
	require.True(t, ok)
	assert.Equal(t, gen.NewOptString(`Bearer realm="control-plane"`), unauthorized.WWWAuthenticate)
}

func TestValidationErrorMessageListsItsFields(t *testing.T) {
	err := Invalid("the request is invalid",
		FieldError{Code: "required", Detail: "a is required"},
		FieldError{Code: "required", Detail: "b is required"})
	require.EqualError(t, err, "the request is invalid: a is required; b is required")
	assert.EqualError(t, Invalidf("%s is required", "c"), "c is required")
}
