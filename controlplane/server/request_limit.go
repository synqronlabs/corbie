// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/ogen-go/ogen/middleware"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/connectedapp"
	"corbie.sh/controlplane/ratelimit"
	rootlimit "corbie.sh/ratelimit"
)

// OperationLimiter reserves request budget. *ratelimit.ValkeyLimiter and
// *ratelimit.MemoryLimiter implement it.
type OperationLimiter interface {
	Reserve(ctx context.Context, buckets []rootlimit.Bucket) (rootlimit.Reservation, error)
}

// limitOperations enforces the operation rate limits the override API edits. A workspace-bound
// operation uses that workspace's override and is keyed by its slug; every other operation uses
// the default and is keyed by the caller's address. An operation with no stored default is left
// unthrottled.
func limitOperations(limiter OperationLimiter, policies *ratelimit.Service, logger *slog.Logger) gen.Middleware {
	return func(req middleware.Request, next middleware.Next) (middleware.Response, error) {
		if limiter == nil || policies == nil || req.OperationID == "" {
			return next(req)
		}
		policy, limited, err := operationPolicy(req, policies)
		if err != nil {
			return middleware.Response{}, err
		}
		if !limited {
			return next(req)
		}
		if _, err := limiter.Reserve(req.Context, []rootlimit.Bucket{{
			Key: operationKey(req), RatePerMinute: policy.RequestsPerMinute, Burst: int(policy.Burst), TokenCost: 1,
			StateTTL: stateTTL(policy.RequestsPerMinute, int(policy.Burst)),
		}}); err != nil {
			if logger != nil {
				logger.InfoContext(req.Context, "control-plane request rate limited", "operation", req.OperationID)
			}
			return middleware.Response{}, err
		}
		return next(req)
	}
}

// operationPolicy is the limit that applies to the request: the workspace's override where the
// operation names one, and the operation default otherwise. A workspace operation with no stored
// default is not limited.
func operationPolicy(req middleware.Request, policies *ratelimit.Service) (ratelimit.RequestPolicy, bool, error) {
	if slug, ok := tenantSlug(req); ok {
		operation, err := policies.TenantOperation(req.Context, slug, req.OperationID)
		if errors.Is(err, ratelimit.ErrOperationNotFound) {
			return ratelimit.RequestPolicy{}, false, nil
		}
		if err != nil {
			return ratelimit.RequestPolicy{}, false, err
		}
		return operation.Effective, true, nil
	}
	operation, found, err := policies.Effective(req.Context, req.OperationID, nil)
	if err != nil {
		return ratelimit.RequestPolicy{}, false, err
	}
	return operation, found, nil
}

// tenantSlug reads the workspace slug from an operation's path parameters.
func tenantSlug(req middleware.Request) (string, bool) {
	raw, ok := req.Params.Path("slug")
	if !ok {
		return "", false
	}
	slug, ok := raw.(gen.TenantSlug)
	if !ok || strings.TrimSpace(string(slug)) == "" {
		return "", false
	}
	return string(slug), true
}

// operationKey scopes one operation's bucket to its workspace or caller address.
func operationKey(req middleware.Request) string {
	scope := "address:" + clientAddress(req.Raw)
	if slug, ok := tenantSlug(req); ok {
		scope = "tenant:" + slug
	}
	return "control-plane:" + req.OperationID + ":" + scope
}

// stateTTL keeps a bucket long enough to refill its burst, so a caller cannot reset the limit by
// waiting for an idle bucket to expire. The cap bounds memory for a very low rate.
func stateTTL(requestsPerMinute float64, burst int) time.Duration {
	if requestsPerMinute <= 0 || burst <= 0 {
		return time.Minute
	}
	ttl := time.Duration(float64(time.Minute) * float64(burst) / requestsPerMinute)
	if ttl < time.Minute {
		return time.Minute
	}
	if ttl > 24*time.Hour {
		return 24 * time.Hour
	}
	return ttl
}

// clientAddress is the caller behind the ingress. The first forwarded address is the client; a
// direct connection falls back to its remote address.
func clientAddress(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		first, _, _ := strings.Cut(forwarded, ",")
		if address := strings.TrimSpace(first); address != "" {
			return address
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}

// LimitEndpoint wraps a handler mounted outside the generated API (the OAuth endpoints) with the
// same limiter. It is per caller address and has no workspace override.
func LimitEndpoint(limiter OperationLimiter, name string, requestsPerMinute float64, burst int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if limiter != nil {
				key := fmt.Sprintf("control-plane:%s:address:%s", name, clientAddress(r))
				if _, err := limiter.Reserve(r.Context(), []rootlimit.Bucket{{
					Key: key, RatePerMinute: requestsPerMinute, Burst: burst, TokenCost: 1,
					StateTTL: stateTTL(requestsPerMinute, burst),
				}}); err != nil {
					writeRateLimited(w, r, err)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// LimitEndpointByClient wraps a handler mounted outside the generated API (the device-flow
// endpoints) with a cap keyed by the OAuth client ID in the request form, in addition to the
// per-address limit. The device-flow operations share one bucket per client. A request with no
// client ID is left to the per-address limit.
func LimitEndpointByClient(limiter OperationLimiter, requestsPerMinute float64, burst int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			clientID := strings.TrimSpace(r.FormValue("client_id"))
			if limiter != nil && clientID != "" && len(clientID) <= maxClientIDLength {
				if _, err := limiter.Reserve(r.Context(), []rootlimit.Bucket{{
					Key: connectedapp.ClientBucket(clientID), RatePerMinute: requestsPerMinute, Burst: burst, TokenCost: 1,
					StateTTL: stateTTL(requestsPerMinute, burst),
				}}); err != nil {
					writeRateLimited(w, r, err)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// maxClientIDLength bounds the bucket key a request can create; registered client IDs are at most
// 200 characters.
const maxClientIDLength = 200

// writeRateLimited answers a mount refused by the limiter with the same problem the generated
// operations produce.
func writeRateLimited(w http.ResponseWriter, r *http.Request, err error) {
	var limited *rootlimit.Error
	if errors.As(err, &limited) && limited.RetryAfter > 0 {
		seconds := int(limited.RetryAfter.Seconds())
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", fmt.Sprintf("%d", seconds))
	}
	problem := api.NewProblem(r.Context(), http.StatusTooManyRequests, "rate_limited", "the request rate limit was exceeded")
	if traceID, ok := api.TraceID(r.Context()).Get(); ok {
		w.Header().Set("X-Trace-ID", traceID)
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusTooManyRequests)
	body, err := problem.MarshalJSON()
	if err != nil {
		return
	}
	_, _ = w.Write(body)
}
