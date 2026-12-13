// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/ogen-go/ogen/middleware"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/telemetry"
)

// errHoldUnavailable is a write whose workspace's holds could not be read: it fails closed.
var errHoldUnavailable = errors.New("server: the workspace's holds cannot be read")

// errorTable is the server's own entries in the one error mapping.
var errorTable = []api.Mapping{
	{Err: errHoldUnavailable, Status: http.StatusServiceUnavailable, Code: "hold_check_unavailable",
		Detail: "the control plane cannot check the workspace's holds; try again"},
}

// holdWrites refuses a write to a workspace under an access hold with 423 tenant_held, before the
// operation runs. It is the generated server's middleware, so it runs after authentication: a
// caller who is not authenticated learns nothing about a workspace's holds. Reads, platform
// operations, and public ones pass, and so does a slug that names no workspace, which the
// operation answers. A hold that cannot be read fails closed.
func holdWrites(holds HoldReader, logger *slog.Logger) middleware.Middleware {
	return func(req middleware.Request, next middleware.Next) (middleware.Response, error) {
		policy, ok := gen.OperationPolicies[req.OperationID]
		if !ok || !policy.TenantBound || !writes(policy.Method) {
			return next(req)
		}
		route, _ := api.RouteFromContext(req.Context)
		slug := route.PathValues["slug"]
		if slug == "" {
			return middleware.Response{}, fmt.Errorf("server: tenant-bound operation %s has no slug", req.OperationID)
		}
		held, err := holds.TenantAccessHeldBySlug(req.Context, slug)
		if err != nil {
			telemetry.LoggerWithTrace(logger, req.Context).ErrorContext(req.Context, "read the workspace's holds",
				"operation", req.OperationID, "err", err)
			return middleware.Response{}, errHoldUnavailable
		}
		if held {
			return middleware.Response{}, api.ErrTenantHeld
		}
		return next(req)
	}
}
