package me

import (
	"context"
	"errors"
	stduuid "uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
)

// errNotAPerson is a user-bound operation without a signed-in person; the security handler admits
// only sessions to these operations.
var errNotAPerson = errors.New("me: the operation needs a signed-in person")

// Handler answers the user-bound operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// GetMe returns the signed-in person, their memberships, and their pending invites.
func (h *Handler) GetMe(ctx context.Context) (gen.GetMeRes, error) {
	p, err := person(ctx)
	if err != nil {
		return api.Fail[gen.GetMeRes](ctx, h.errs, err), nil
	}
	me, err := h.svc.Get(ctx, p)
	if err != nil {
		return api.Fail[gen.GetMeRes](ctx, h.errs, err), nil
	}
	user := gen.User{ID: stduuid.UUID(me.User.ID), DisplayName: me.User.DisplayName, IsPlatformAdmin: me.User.IsPlatformAdmin}
	if me.User.Email != nil {
		user.Email = gen.NewOptString(*me.User.Email)
	}
	memberships := make([]gen.Membership, len(me.Memberships))
	for i, m := range me.Memberships {
		memberships[i] = gen.Membership{TenantID: stduuid.UUID(m.TenantID), Slug: gen.TenantSlug(m.Slug), Role: gen.MemberRole(m.Role)}
	}
	invites := make([]gen.PendingInvite, len(me.Invites))
	for i, invite := range me.Invites {
		invites[i] = gen.PendingInvite{
			ID: stduuid.UUID(invite.ID), TenantID: stduuid.UUID(invite.TenantID),
			Slug: gen.TenantSlug(invite.Slug), Role: gen.MemberRole(invite.Role), ExpiresAt: invite.ExpiresAt.UTC(),
		}
	}
	return &gen.MeHeaders{XTraceID: api.TraceID(ctx), Response: gen.Me{User: user, Memberships: memberships, PendingInvites: invites}}, nil
}

// SignOut revokes the request's session.
func (h *Handler) SignOut(ctx context.Context) (gen.SignOutRes, error) {
	p, err := person(ctx)
	if err != nil {
		return api.Fail[gen.SignOutRes](ctx, h.errs, err), nil
	}
	if err := h.svc.SignOut(ctx, p); err != nil {
		return api.Fail[gen.SignOutRes](ctx, h.errs, err), nil
	}
	return &gen.SignOutNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// CreateWorkspace creates a workspace with the caller as its first owner.
func (h *Handler) CreateWorkspace(ctx context.Context, req *gen.CreateTenantRequest) (gen.CreateWorkspaceRes, error) {
	p, err := person(ctx)
	if err != nil {
		return api.Fail[gen.CreateWorkspaceRes](ctx, h.errs, err), nil
	}
	t, err := h.svc.CreateWorkspace(ctx, p, string(req.Slug))
	if err != nil {
		return api.Fail[gen.CreateWorkspaceRes](ctx, h.errs, err), nil
	}
	return &gen.CreateTenantCreatedHeaders{
		Location: gen.NewOptString("/v1/tenants/" + t.Slug),
		XTraceID: api.TraceID(ctx),
		Response: tenant.ToAPI(t, tenant.Held{}),
	}, nil
}

// person is the operation's signed-in person.
func person(ctx context.Context) (identity.Principal, error) {
	p, ok := identity.FromContext(ctx)
	if !ok || p.Kind != identity.Human {
		return identity.Principal{}, errNotAPerson
	}
	return p, nil
}
