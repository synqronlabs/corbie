// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"uuid"

	"corbie.sh/controlplane/api/gen"
	"corbie.sh/identity"
	"corbie.sh/ratelimit"
	"corbie.sh/telemetry"
)

// codePattern is the contract's pattern for a problem code (openapi/components/schemas).
var codePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// ErrTenantHeld is a write to a workspace under an access hold: 423 tenant_held. The problem does
// not say why the workspace is held; core never interprets a hold's reason.
var ErrTenantHeld = errors.New("api: the workspace is under an access hold")

// ErrInvalidRequest is a malformed list filter: 400 invalid_request. List operations declare 400
// for an invalid filter, not the 422 a request body's validation failure uses.
var ErrInvalidRequest = errors.New("api: invalid request filter")

// requestError is an invalid list filter with its caller-visible detail.
type requestError struct{ detail string }

// Error implements the error interface.
func (e *requestError) Error() string { return e.detail }

// Unwrap returns the sentinel the error mapping matches.
func (e *requestError) Unwrap() error { return ErrInvalidRequest }

// Detailer is an error that carries a caller-visible detail for its mapping. A resource wraps a
// sentinel with WithDetail when the reason names a value the caller can act on.
type Detailer interface{ ProblemDetail() string }

// detailedError is a mapped sentinel with a per-occurrence detail.
type detailedError struct {
	err    error
	detail string
}

// Error implements the error interface.
func (e *detailedError) Error() string { return e.err.Error() }

// Unwrap returns the sentinel the error mapping matches.
func (e *detailedError) Unwrap() error { return e.err }

// ProblemDetail returns the detail shown to the caller.
func (e *detailedError) ProblemDetail() string { return e.detail }

// WithDetail wraps a mapped error with a formatted caller-visible detail.
func WithDetail(err error, format string, args ...any) error {
	return &detailedError{err: err, detail: fmt.Sprintf(format, args...)}
}

// A Mapping names the problem one error becomes. Each resource declares its domain errors in a
// table of mappings, and the server joins every table into one Errors, so no handler chooses a
// status (ARCHITECTURE.md, "Errors map to HTTP once").
type Mapping struct {
	// Err is matched with errors.Is, so a wrapped error maps like the one it wraps.
	Err    error
	Status int
	Code   string
	// Detail is shown to the caller: it must not carry secrets or another workspace's data.
	Detail string
}

// Errors is the one mapping from errors to problems.
type Errors struct {
	logger   *slog.Logger
	mappings []Mapping
}

// NewErrors joins the resources' tables. A table that maps the same error twice, a status that is
// not a client or server error, or a code outside the contract's pattern fails construction.
func NewErrors(logger *slog.Logger, tables ...[]Mapping) (*Errors, error) {
	if logger == nil {
		return nil, errors.New("api: errors need a logger")
	}
	e := &Errors{logger: logger}
	for _, table := range tables {
		for _, m := range table {
			if err := e.add(m); err != nil {
				return nil, err
			}
		}
	}
	return e, nil
}

func (e *Errors) add(m Mapping) error {
	switch {
	case m.Err == nil:
		return fmt.Errorf("api: mapping for %q has no error", m.Code)
	case m.Status < 400 || m.Status > 599:
		return fmt.Errorf("api: mapping for %w has status %d, not an error", m.Err, m.Status)
	case !codePattern.MatchString(m.Code):
		return fmt.Errorf("api: mapping for %w has code %q, outside the contract's pattern", m.Err, m.Code)
	}
	for _, existing := range e.mappings {
		if errors.Is(existing.Err, m.Err) {
			return fmt.Errorf("api: %w is mapped twice", m.Err)
		}
	}
	e.mappings = append(e.mappings, m)
	return nil
}

// failure is a problem ready to send: its status, its body, and the Retry-After value, if any.
type failure struct {
	status     int
	problem    gen.Problem
	retryAfter string
}

// failure turns err into the problem it maps to. The built-in kinds come first: a validation
// error, a held workspace, an invalid page token, and a rate limit. A mapped server error (5xx) is
// logged before it is returned, because its cause is an operator's problem the caller cannot see.
// An error that nothing maps is an internal error: the cause is logged with the request's trace,
// and the caller learns nothing about it.
func (e *Errors) failure(ctx context.Context, err error) failure {
	if f, ok := e.known(ctx, err); ok {
		if f.status >= http.StatusInternalServerError {
			e.requestLogger(ctx).ErrorContext(ctx, "control-plane request failed",
				"status", f.status, "code", f.problem.Code, "err", err)
		}
		return f
	}
	e.requestLogger(ctx).ErrorContext(ctx, "control-plane request failed",
		"status", http.StatusInternalServerError, "err", err)
	return failure{
		status:  http.StatusInternalServerError,
		problem: NewProblem(ctx, http.StatusInternalServerError, "internal_error", "the control plane could not complete the request"),
	}
}

// requestLogger is the logger with the request's trace, its operation, and the workspace and
// principal it was authorized as, when they are known. None of these carry a secret.
func (e *Errors) requestLogger(ctx context.Context) *slog.Logger {
	logger := telemetry.LoggerWithTrace(e.logger, ctx)
	if route, ok := RouteFromContext(ctx); ok && route.Matched {
		logger = logger.With("operation", route.OperationID)
	}
	if p, ok := identity.FromContext(ctx); ok {
		if p.TenantID != (uuid.UUID{}) {
			logger = logger.With("tenant_id", p.TenantID)
		}
		logger = logger.With("principal", p.Actor())
	}
	return logger
}

// known maps err when it is a built-in kind or in a resource's table.
func (e *Errors) known(ctx context.Context, err error) (failure, bool) {
	var invalid *ValidationError
	if errors.As(err, &invalid) {
		problem := NewProblem(ctx, http.StatusUnprocessableEntity, "validation_failed", invalid.Detail)
		problem.Errors = invalid.problemErrors()
		return failure{status: http.StatusUnprocessableEntity, problem: problem}, true
	}
	if errors.Is(err, ErrTenantHeld) {
		return failure{
			status:  http.StatusLocked,
			problem: NewProblem(ctx, http.StatusLocked, "tenant_held", "the workspace is on hold and cannot be changed"),
		}, true
	}
	if errors.Is(err, ErrInvalidRequest) {
		return failure{
			status:  http.StatusBadRequest,
			problem: NewProblem(ctx, http.StatusBadRequest, "invalid_request", err.Error()),
		}, true
	}
	if errors.Is(err, ErrInvalidPageToken) {
		return failure{
			status:  http.StatusBadRequest,
			problem: NewProblem(ctx, http.StatusBadRequest, "invalid_page_token", "page_token is invalid for this request"),
		}, true
	}
	var limited *ratelimit.Error
	if errors.As(err, &limited) {
		return failure{
			status:     http.StatusTooManyRequests,
			problem:    NewProblem(ctx, http.StatusTooManyRequests, "rate_limited", "the workspace operation rate limit was exceeded"),
			retryAfter: retryAfterSeconds(limited),
		}, true
	}
	for _, m := range e.mappings {
		if errors.Is(err, m.Err) {
			detail := m.Detail
			var detailed Detailer
			if errors.As(err, &detailed) {
				detail = detailed.ProblemDetail()
			}
			return failure{status: m.Status, problem: NewProblem(ctx, m.Status, m.Code, detail)}, true
		}
	}
	return failure{}, false
}

// retryAfterSeconds is the whole seconds a limited caller waits, at least one.
func retryAfterSeconds(limited *ratelimit.Error) string {
	return strconv.Itoa(max(1, int(math.Ceil(limited.RetryAfter.Seconds()))))
}

// A ValidationError is a request that is well formed but fails domain validation: 422 with code
// validation_failed. Detail and every field's detail are shown to the caller.
type ValidationError struct {
	Detail string
	Fields []FieldError
}

// A FieldError is one invalid value. Pointer is an RFC 6901 JSON Pointer into the request body
// when the value is there, and empty otherwise; Code is a stable issue code.
type FieldError struct {
	Pointer string
	Code    string
	Detail  string
}

// Invalid returns a validation error with detail and the invalid fields, if any are known.
func Invalid(detail string, fields ...FieldError) error {
	return &ValidationError{Detail: detail, Fields: fields}
}

// InvalidRequestf returns an invalid-list-filter error with a formatted detail: 400
// invalid_request.
func InvalidRequestf(format string, args ...any) error {
	return &requestError{detail: fmt.Sprintf(format, args...)}
}

// Invalidf returns a validation error whose detail is formatted, for checks that name one value.
func Invalidf(format string, args ...any) error {
	return &ValidationError{Detail: fmt.Sprintf(format, args...)}
}

func (e *ValidationError) Error() string {
	if len(e.Fields) == 0 {
		return e.Detail
	}
	parts := make([]string, 0, len(e.Fields))
	for _, f := range e.Fields {
		parts = append(parts, f.Detail)
	}
	return e.Detail + ": " + strings.Join(parts, "; ")
}

func (e *ValidationError) problemErrors() []gen.ProblemError {
	if len(e.Fields) == 0 {
		return nil
	}
	out := make([]gen.ProblemError, 0, len(e.Fields))
	for _, f := range e.Fields {
		item := gen.ProblemError{Code: f.Code, Detail: f.Detail}
		if f.Pointer != "" {
			item.Pointer = gen.NewOptString(f.Pointer)
		}
		out = append(out, item)
	}
	return out
}
