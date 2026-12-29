// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package tenant

import (
	"context"
	"errors"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// pageKey binds a workspace list's page tokens to the list.
const pageKey = "platform-tenants"

// actor names who made a change, as the hold history records it: the authenticated caller. The
// security handler admits only platform administrators' sessions to these operations, so a
// missing principal is a wiring fault and is recorded as the operator.
func actor(ctx context.Context) string {
	if p, ok := identity.FromContext(ctx); ok {
		return p.Actor()
	}
	return OperatorOwner
}

// errNotResolved is a tenant-bound operation that reached its handler without Resolve.
var errNotResolved = errors.New("tenant: the operation's workspace was not resolved")

// Handler answers the workspace and hold operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// GetTenant returns the workspace Resolve resolved and the scopes it is held in.
func (h *Handler) GetTenant(ctx context.Context, _ gen.GetTenantParams) (gen.GetTenantRes, error) {
	t, err := Current(ctx)
	if err != nil {
		return api.Fail[gen.GetTenantRes](ctx, h.errs, err), nil
	}
	held, err := h.svc.Held(ctx, t.ID)
	if err != nil {
		return api.Fail[gen.GetTenantRes](ctx, h.errs, err), nil
	}
	return &gen.TenantHeaders{XTraceID: api.TraceID(ctx), Response: ToAPI(t, held)}, nil
}

// GetPlatformTenant returns any workspace for a platform administrator, with the scopes it is
// held in. Membership in the workspace is not required.
func (h *Handler) GetPlatformTenant(ctx context.Context, params gen.GetPlatformTenantParams) (gen.GetPlatformTenantRes, error) {
	summary, err := h.svc.Get(ctx, string(params.Slug))
	if err != nil {
		return api.Fail[gen.GetPlatformTenantRes](ctx, h.errs, err), nil
	}
	return &gen.TenantHeaders{XTraceID: api.TraceID(ctx), Response: ToAPI(summary.Tenant, summary.Held)}, nil
}

// ListTenants returns one page of workspaces in slug order.
func (h *Handler) ListTenants(ctx context.Context, params gen.ListTenantsParams) (gen.ListTenantsRes, error) {
	page, err := api.ParsePage(params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""), pageKey, 2, false)
	if err != nil {
		return api.Fail[gen.ListTenantsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, page)
	if err != nil {
		return api.Fail[gen.ListTenantsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(s Summary) []string { return []string{s.Slug, s.ID.String()} })
	if err != nil {
		return api.Fail[gen.ListTenantsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.Tenant, len(rows))
	for i, row := range rows {
		out[i] = ToAPI(row.Tenant, row.Held)
	}
	res := &gen.ListTenantsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// CreateTenant makes an active workspace with no members.
func (h *Handler) CreateTenant(ctx context.Context, req *gen.CreateTenantRequest) (gen.CreateTenantRes, error) {
	t, err := h.svc.Create(ctx, string(req.Slug))
	if err != nil {
		return api.Fail[gen.CreateTenantRes](ctx, h.errs, err), nil
	}
	return &gen.CreateTenantCreatedHeaders{
		Location: gen.NewOptString("/v1/tenants/" + t.Slug),
		XTraceID: api.TraceID(ctx),
		Response: ToAPI(t, Held{}),
	}, nil
}

// RequestTenantDeletion closes the workspace and releases its holds.
func (h *Handler) RequestTenantDeletion(ctx context.Context, params gen.RequestTenantDeletionParams) (gen.RequestTenantDeletionRes, error) {
	t, err := h.svc.Close(ctx, string(params.Slug), actor(ctx))
	if err != nil {
		return api.Fail[gen.RequestTenantDeletionRes](ctx, h.errs, err), nil
	}
	held, err := h.svc.Held(ctx, t.ID)
	if err != nil {
		return api.Fail[gen.RequestTenantDeletionRes](ctx, h.errs, err), nil
	}
	return &gen.TenantHeaders{XTraceID: api.TraceID(ctx), Response: ToAPI(t, held)}, nil
}

// ListTenantHolds returns every owner's hold on the workspace.
func (h *Handler) ListTenantHolds(ctx context.Context, params gen.ListTenantHoldsParams) (gen.ListTenantHoldsRes, error) {
	holds, err := h.svc.Holds(ctx, string(params.Slug))
	if err != nil {
		return api.Fail[gen.ListTenantHoldsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.TenantHold, len(holds))
	for i, hold := range holds {
		out[i] = holdToAPI(hold)
	}
	return &gen.ListTenantHoldsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// CreateTenantHold sets the operator's hold on the workspace in the scope.
func (h *Handler) CreateTenantHold(ctx context.Context, req *gen.SetTenantHoldRequest, params gen.CreateTenantHoldParams) (gen.CreateTenantHoldRes, error) {
	reason, err := holdReason(req.Reason)
	if err != nil {
		return api.Fail[gen.CreateTenantHoldRes](ctx, h.errs, err), nil
	}
	hold, err := h.svc.SetHold(ctx, HoldChange{
		Slug: string(params.Slug), Scope: string(params.Scope), Owner: OperatorOwner, Reason: reason, Actor: actor(ctx),
	})
	if err != nil {
		return api.Fail[gen.CreateTenantHoldRes](ctx, h.errs, err), nil
	}
	return &gen.TenantHoldHeaders{XTraceID: api.TraceID(ctx), Response: holdToAPI(hold)}, nil
}

// DeleteTenantHold releases the operator's hold on the workspace in the scope.
func (h *Handler) DeleteTenantHold(ctx context.Context, params gen.DeleteTenantHoldParams) (gen.DeleteTenantHoldRes, error) {
	change := HoldChange{Slug: string(params.Slug), Scope: string(params.Scope), Owner: OperatorOwner, Actor: actor(ctx)}
	if err := h.svc.ReleaseHold(ctx, change); err != nil {
		return api.Fail[gen.DeleteTenantHoldRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteTenantHoldNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// ToAPI is the workspace as the API shows it.
func ToAPI(t Tenant, held Held) gen.Tenant {
	out := gen.Tenant{
		ID:        t.ID,
		Slug:      gen.TenantSlug(t.Slug),
		Status:    gen.TenantStatus(t.State.String()),
		CreatedAt: t.CreatedAt,
		Held:      gen.TenantHeld{Access: held.Access, Outbound: held.Outbound},
	}
	if t.ClosedAt != nil {
		out.ClosedAt = gen.NewOptDateTime(*t.ClosedAt)
	}
	return out
}

// holdToAPI is a hold as the API shows it.
func holdToAPI(hold db.TenantHold) gen.TenantHold {
	return gen.TenantHold{
		Scope:  gen.TenantHoldScope(hold.Scope),
		Owner:  hold.Owner,
		Reason: hold.Reason,
		SetBy:  hold.SetBy,
		SetAt:  hold.SetAt.UTC(),
	}
}
