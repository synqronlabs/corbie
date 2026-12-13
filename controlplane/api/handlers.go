// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/ogen-go/ogen/ogenerrors"

	"corbie.sh/controlplane/api/gen"
	"corbie.sh/telemetry"
)

// pageTokenParam is the query parameter every paginated operation reads its cursor from.
const pageTokenParam = "page_token"

// ServerOptions are the generated server's options for answering what no operation handles: an
// unknown route, a method the route does not have, and an error from ogen's own decoding,
// security, or middleware. Each answers with a problem.
func (e *Errors) ServerOptions() []gen.ServerOption {
	return []gen.ServerOption{
		gen.WithNotFound(e.notFound),
		gen.WithMethodNotAllowed(e.methodNotAllowed),
		gen.WithErrorHandler(e.handleError),
	}
}

func (e *Errors) notFound(w http.ResponseWriter, r *http.Request) {
	e.write(w, r.Context(), failure{
		status:  http.StatusNotFound,
		problem: NewProblem(r.Context(), http.StatusNotFound, "route_not_found", "the requested API route was not found"),
	})
}

// methodNotAllowed answers a CORS preflight with no content and any other method the route lacks
// with 405 and the methods it has.
func (e *Errors) methodNotAllowed(w http.ResponseWriter, r *http.Request, allowed string) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Allow", allowed)
	e.write(w, r.Context(), failure{
		status:  http.StatusMethodNotAllowed,
		problem: NewProblem(r.Context(), http.StatusMethodNotAllowed, "method_not_allowed", "the HTTP method is not allowed for this API route"),
	})
}

// handleError answers an error ogen raised before or around an operation. An error a resource or
// a middleware maps is answered as mapped; otherwise ogen's own status chooses the problem.
func (e *Errors) handleError(ctx context.Context, w http.ResponseWriter, _ *http.Request, err error) {
	if f, ok := e.known(ctx, err); ok {
		e.write(w, ctx, f)
		return
	}
	e.write(w, ctx, e.ogenFailure(ctx, err))
}

// ogenFailure chooses the problem for an error from ogen's request handling.
func (e *Errors) ogenFailure(ctx context.Context, err error) failure {
	status := ogenerrors.ErrorCode(err)
	code, detail := "invalid_request", "the request does not match the API contract"
	var tooLarge *http.MaxBytesError
	var param *ogenerrors.DecodeParamError
	switch {
	case errors.As(err, &tooLarge):
		status, code, detail = http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the "+requestBodyLimitLabel+" size limit"
	case errors.As(err, &param) && param.Name == pageTokenParam:
		status, code, detail = http.StatusBadRequest, "invalid_page_token", "page_token is invalid for this request"
	case status == http.StatusUnauthorized:
		code, detail = "authentication_required", "a valid bearer token is required"
	case status == http.StatusUnsupportedMediaType:
		code, detail = "unsupported_media_type", "the request content type is not supported"
	case status == http.StatusNotImplemented:
		code, detail = "not_implemented", "the requested API operation is not implemented"
	case status == http.StatusInternalServerError:
		code, detail = "internal_error", "the control plane could not complete the request"
		telemetry.LoggerWithTrace(e.logger, ctx).ErrorContext(ctx, "control-plane request processing failed", "err", err)
	}
	return failure{status: status, problem: NewProblem(ctx, status, code, detail)}
}

// WriteError answers, from middleware outside an operation, with the problem err maps to: the
// same answer an operation's Fail gives, written directly.
func (e *Errors) WriteError(w http.ResponseWriter, ctx context.Context, err error) {
	e.write(w, ctx, e.failure(ctx, err))
}

// WriteProblem answers, from middleware outside an operation, with a problem that is not an
// error's mapping: status, a stable code, and a detail safe to show the caller.
func (e *Errors) WriteProblem(w http.ResponseWriter, ctx context.Context, status int, code, detail string) {
	e.write(w, ctx, failure{status: status, problem: NewProblem(ctx, status, code, detail)})
}

// write sends f outside ogen's response encoding. A body that cannot be encoded is replaced by a
// fixed internal-error body, so the caller always receives a problem.
func (e *Errors) write(w http.ResponseWriter, ctx context.Context, f failure) {
	payload, err := f.problem.MarshalJSON()
	if err != nil {
		telemetry.LoggerWithTrace(e.logger, ctx).ErrorContext(ctx, "encode problem response", "status", f.status, "code", f.problem.Code, "err", err)
		f.status = http.StatusInternalServerError
		payload = []byte(`{"type":"` + problemTypePrefix + `internal_error","title":"Internal Server Error","status":500,"code":"internal_error"}`)
	}
	header := w.Header()
	if f.status == http.StatusUnauthorized {
		header.Set("WWW-Authenticate", bearerChallenge)
	}
	if f.retryAfter != "" {
		header.Set("Retry-After", f.retryAfter)
	}
	if traceID, ok := TraceID(ctx).Get(); ok {
		header.Set("X-Trace-ID", traceID)
	}
	header.Set("Content-Type", "application/problem+json")
	w.WriteHeader(f.status)
	_, _ = w.Write(payload)
}
