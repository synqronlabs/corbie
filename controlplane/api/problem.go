// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package api is the control plane's HTTP layer that every resource shares: RFC 9457 problem
// responses and the one mapping from errors to them, request classification and the request-body
// limit, pagination, list filters, request validation helpers, and the transaction runner. A
// resource package imports it; it imports no resource package (core/ARCHITECTURE.md, "Control
// plane"). The generated server and models are in api/gen.
package api

import (
	"context"
	"net/http"
	"strings"

	"go.opentelemetry.io/otel/trace"

	"corbie.sh/controlplane/api/gen"
)

// problemTypePrefix starts every problem's type; the code completes it (openapi/CONVENTIONS.md).
const problemTypePrefix = "urn:corbie:problem:"

// NewProblem returns the problem body for one occurrence: status and its standard title, the
// stable code, detail when it is not blank, and the request's trace ID when there is one. detail
// is shown to the caller, so it must not carry secrets or another workspace's data.
func NewProblem(ctx context.Context, status int, code, detail string) gen.Problem {
	problem := gen.Problem{
		Type:   problemTypePrefix + code,
		Title:  http.StatusText(status),
		Status: status,
		Code:   code,
	}
	if detail = strings.TrimSpace(detail); detail != "" {
		problem.Detail = gen.NewOptString(detail)
	}
	problem.TraceID = TraceID(ctx)
	return problem
}

// TraceID returns the request's trace ID, for a problem's trace_id and the X-Trace-ID header. It
// is unset when the request has no valid trace.
func TraceID(ctx context.Context) gen.OptString {
	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.IsValid() {
		return gen.OptString{}
	}
	return gen.NewOptString(spanContext.TraceID().String())
}
