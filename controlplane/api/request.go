// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"net/http"
	"strings"

	"corbie.sh/controlplane/api/gen"
)

// requestBodyLimit bounds every request body (openapi/CONVENTIONS.md); a larger body is 413
// request_too_large.
const (
	requestBodyLimit      = 2 << 20
	requestBodyLimitLabel = "2 MiB"
)

// Route is the operation a request matched, found before any other middleware runs, so that
// authorization, rate limits, logs, and metrics all name the same operation.
type Route struct {
	// OperationID is empty, and Matched false, for a request no operation matches.
	OperationID string
	// Pattern is the contract's path, such as /v1/tenants/{slug}; an unmatched request has /v1.
	Pattern    string
	PathValues map[string]string
	Matched    bool
}

type routeKey struct{}

// RouteFromContext returns the route Classify recorded.
func RouteFromContext(ctx context.Context) (Route, bool) {
	route, ok := ctx.Value(routeKey{}).(Route)
	return route, ok
}

// WithRoute returns ctx carrying route, as Classify records it, for tests of what reads it.
func WithRoute(ctx context.Context, route Route) context.Context {
	return context.WithValue(ctx, routeKey{}, route)
}

// Classify records each request's route in its context before calling next.
func Classify(server *gen.Server, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := Route{Pattern: "/v1"}
		if found, ok := server.FindPath(r.Method, r.URL); ok {
			route = Route{
				OperationID: found.OperationID(),
				Pattern:     found.PathPattern(),
				PathValues:  PathValues(found.PathPattern(), found.Args()),
				Matched:     true,
			}
		}
		next.ServeHTTP(w, r.WithContext(WithRoute(r.Context(), route)))
	})
}

// PathValues names a route's arguments by the parameters in its pattern, in order. A second
// generated contract uses it so every API names path values the same way.
func PathValues(pattern string, args []string) map[string]string {
	values := make(map[string]string, len(args))
	next := 0
	for segment := range strings.SplitSeq(strings.Trim(pattern, "/"), "/") {
		if next >= len(args) || len(segment) < 3 || segment[0] != '{' || segment[len(segment)-1] != '}' {
			continue
		}
		values[segment[1:len(segment)-1]] = args[next]
		next++
	}
	return values
}

// LimitBody bounds every request body. Reading past the limit fails with *http.MaxBytesError,
// which the generated server's error handler answers as 413.
func LimitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, requestBodyLimit)
		}
		next.ServeHTTP(w, r)
	})
}
