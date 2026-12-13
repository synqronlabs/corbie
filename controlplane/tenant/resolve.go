// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package tenant

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/ogen-go/ogen/middleware"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	db "corbie.sh/store/postgres/gen"
)

// Reader reads a workspace by its slug. *db.Queries implements it.
type Reader interface {
	GetTenantBySlug(ctx context.Context, slug string) (db.Tenant, error)
}

type tenantKey struct{}

// FromContext returns the workspace Resolve resolved for a tenant-bound operation.
func FromContext(ctx context.Context) (Tenant, bool) {
	t, ok := ctx.Value(tenantKey{}).(Tenant)
	return t, ok
}

// Current returns the workspace Resolve resolved for a tenant-bound operation. Its absence is a
// wiring fault, answered as an internal error.
func Current(ctx context.Context) (Tenant, error) {
	t, ok := FromContext(ctx)
	if !ok {
		return Tenant{}, errNotResolved
	}
	return t, nil
}

// WithTenant returns ctx carrying t, for tests of a resource's handler.
func WithTenant(ctx context.Context, t Tenant) context.Context {
	return context.WithValue(ctx, tenantKey{}, t)
}

// Resolve is the generated server's middleware that resolves the workspace a tenant-bound operation
// names, once, before the operation runs: an unknown slug is 404 tenant_not_found, and a write to a
// closed workspace is 409 tenant_closed. It runs after authentication.
func Resolve(reader Reader) middleware.Middleware {
	return func(req middleware.Request, next middleware.Next) (middleware.Response, error) {
		policy, ok := gen.OperationPolicies[req.OperationID]
		if !ok || !policy.TenantBound {
			return next(req)
		}
		route, _ := api.RouteFromContext(req.Context)
		t, err := lookup(req.Context, reader, route.PathValues["slug"])
		if err != nil {
			return middleware.Response{}, err
		}
		if t.State == Closed && writes(policy.Method) {
			return middleware.Response{}, ErrClosed
		}
		req.SetContext(WithTenant(req.Context, t))
		return next(req)
	}
}

// Resolver is Resolve over the service's store.
func (s *Service) Resolver() middleware.Middleware { return Resolve(s.store) }

// lookup reads the workspace slug names.
func lookup(ctx context.Context, reader Reader, slug string) (Tenant, error) {
	if slug == "" {
		return Tenant{}, ErrNotFound
	}
	row, err := reader.GetTenantBySlug(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return Tenant{}, ErrNotFound
	}
	if err != nil {
		return Tenant{}, fmt.Errorf("tenant: read %q: %w", slug, err)
	}
	return fromRow(row), nil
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
