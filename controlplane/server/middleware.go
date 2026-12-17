// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/telemetry"
)

// instrument traces, measures, and logs each request under its route, and turns a panic into a
// logged 500 problem instead of a dropped connection.
func instrument(logger *slog.Logger, problems *api.Errors, route func(*http.Request) string, next http.Handler) http.Handler {
	observed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := route(r)
		started := time.Now()
		recorder := &statusRecorder{ResponseWriter: w}
		if labeler, ok := otelhttp.LabelerFromContext(r.Context()); ok {
			labeler.Add(semconv.HTTPRoute(name))
		}
		trace.SpanFromContext(r.Context()).SetAttributes(semconv.HTTPRoute(name))
		defer func() {
			if recovered := recover(); recovered != nil {
				recoverPanic(logger, problems, recorder, r, recovered)
			}
			telemetry.LoggerWithTrace(logger, r.Context()).InfoContext(r.Context(), "control-plane request",
				"method", r.Method, "route", name, "status", recorder.statusCode(),
				"duration_ms", time.Since(started).Milliseconds(), "bytes", recorder.written)
		}()
		next.ServeHTTP(recorder, r)
	})
	// The API is public, so a caller's traceparent is linked, not followed: with parent-based
	// sampling, following it would let any client choose which of its requests are traced.
	return otelhttp.NewHandler(observed, "control-plane",
		otelhttp.WithPublicEndpointFn(telemetry.PublicEndpoint),
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string { return r.Method + " " + route(r) }))
}

// recoverPanic records a handler's panic and answers 500 if nothing was written yet.
func recoverPanic(logger *slog.Logger, problems *api.Errors, w *statusRecorder, r *http.Request, recovered any) {
	err := fmt.Errorf("panic: %v", recovered)
	span := trace.SpanFromContext(r.Context())
	span.RecordError(err)
	span.SetStatus(codes.Error, "request handler panic")
	telemetry.LoggerWithTrace(logger, r.Context()).ErrorContext(r.Context(), "control-plane request panic",
		"err", err, "stack", string(debug.Stack()))
	if w.status == 0 {
		problems.WriteProblem(w, r.Context(), http.StatusInternalServerError, "internal_error", "the control plane could not complete the request")
	}
}

// limitWrites bounds the body of every write (api.LimitBody); reads carry none.
func limitWrites(next http.Handler) http.Handler {
	limited := api.LimitBody(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if writes(r.Method) {
			limited.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// gatePolicy refuses an operation the generated server routes but the contract's policy table
// lacks: the two are generated from the same contract, so that is a broken build, and failing
// closed keeps it from running without its policy.
func gatePolicy(problems *api.Errors, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route, ok := api.RouteFromContext(r.Context())
		if ok && route.Matched {
			if _, known := gen.OperationPolicies[route.OperationID]; !known {
				problems.WriteProblem(w, r.Context(), http.StatusInternalServerError, "authorization_policy_missing", "the operation is not available")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// writes reports whether method changes state.
func writes(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

// statusRecorder keeps the status and size a handler wrote, for the request log.
type statusRecorder struct {
	http.ResponseWriter
	status  int
	written int64
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.written += int64(n)
	return n, err
}

func (r *statusRecorder) statusCode() int {
	if r.status == 0 {
		return http.StatusOK
	}
	return r.status
}
