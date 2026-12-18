// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"net/http"

	"corbie.sh/controlplane/api/gen"
)

// bearerChallenge answers a 401, naming the scheme the contract declares.
const bearerChallenge = `Bearer realm="control-plane"` //nolint:gosec // G101: the WWW-Authenticate challenge names the scheme; it is not a credential.

// Fail turns err into the problem response an operation returns. R is the operation's result type,
// for example gen.CreateListenerRes; every per-status problem type the contract declares for the
// operation implements it. When the operation does not declare the status err maps to, the mapping
// does not fit the contract: Fail logs that and answers 500 instead, which every operation
// declares.
func Fail[R any](ctx context.Context, e *Errors, err error) R {
	f := e.failure(ctx, err)
	if res, ok := f.response(ctx).(R); ok {
		return res
	}
	e.requestLogger(ctx).ErrorContext(ctx, "operation does not declare the problem's status",
		"status", f.status, "code", f.problem.Code, "err", err)
	internal := failure{
		status:  http.StatusInternalServerError,
		problem: NewProblem(ctx, http.StatusInternalServerError, "internal_error", "the control plane could not complete the request"),
	}
	res, _ := internal.response(ctx).(R)
	return res
}

// response is the generated per-status type that carries f, with its headers. It is the only
// place a status chooses a type; a status the contract has no shared response for is answered as
// an internal error.
func (f failure) response(ctx context.Context) any {
	traceID := TraceID(ctx)
	switch f.status {
	case http.StatusBadRequest:
		return &gen.BadRequestHeaders{XTraceID: traceID, Response: f.problem}
	case http.StatusUnauthorized:
		return &gen.UnauthorizedHeaders{WWWAuthenticate: gen.NewOptString(bearerChallenge), XTraceID: traceID, Response: f.problem}
	case http.StatusForbidden:
		return &gen.ForbiddenHeaders{XTraceID: traceID, Response: f.problem}
	case http.StatusNotFound:
		return &gen.NotFoundHeaders{XTraceID: traceID, Response: f.problem}
	case http.StatusConflict:
		return &gen.ConflictHeaders{XTraceID: traceID, Response: f.problem}
	case http.StatusRequestEntityTooLarge:
		return &gen.ContentTooLargeHeaders{XTraceID: traceID, Response: f.problem}
	case http.StatusUnsupportedMediaType:
		return &gen.UnsupportedMediaTypeHeaders{XTraceID: traceID, Response: f.problem}
	case http.StatusUnprocessableEntity:
		return &gen.UnprocessableContentHeaders{XTraceID: traceID, Response: f.problem}
	case http.StatusLocked:
		return &gen.LockedHeaders{XTraceID: traceID, Response: f.problem}
	case http.StatusTooManyRequests:
		return &gen.TooManyRequestsHeaders{RetryAfter: optString(f.retryAfter), XTraceID: traceID, Response: f.problem}
	case http.StatusServiceUnavailable:
		return &gen.ServiceUnavailableHeaders{RetryAfter: optString(f.retryAfter), XTraceID: traceID, Response: f.problem}
	default:
		return &gen.InternalServerErrorHeaders{XTraceID: traceID, Response: f.problem}
	}
}

func optString(value string) gen.OptString {
	if value == "" {
		return gen.OptString{}
	}
	return gen.NewOptString(value)
}
