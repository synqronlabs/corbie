// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package me

import (
	"context"
	"errors"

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
	user := gen.User{ID: me.User.ID, DisplayName: me.User.DisplayName, IsPlatformAdmin: me.User.IsPlatformAdmin}
	if me.User.Email != nil {
		user.Email = gen.NewOptString(*me.User.Email)
	}
	memberships := make([]gen.Membership, len(me.Memberships))
	for i, m := range me.Memberships {
		memberships[i] = gen.Membership{TenantID: m.TenantID, Slug: gen.TenantSlug(m.Slug), Role: gen.MemberRole(m.Role)}
	}
	invites := make([]gen.PendingInvite, len(me.Invites))
	for i, invite := range me.Invites {
		invites[i] = gen.PendingInvite{
			ID: invite.ID, TenantID: invite.TenantID,
			Slug: gen.TenantSlug(invite.Slug), Role: gen.MemberRole(invite.Role), ExpiresAt: invite.ExpiresAt.UTC(),
		}
	}
	return &gen.MeHeaders{XTraceID: api.TraceID(ctx), Response: gen.Me{User: user, Memberships: memberships, PendingInvites: invites}}, nil
}

// ListSignInMethods returns the signed-in user's methods, oldest first.
func (h *Handler) ListSignInMethods(ctx context.Context) (gen.ListSignInMethodsRes, error) {
	p, err := person(ctx)
	if err != nil {
		return api.Fail[gen.ListSignInMethodsRes](ctx, h.errs, err), nil
	}
	methods, err := h.svc.ListSignInMethods(ctx, p)
	if err != nil {
		return api.Fail[gen.ListSignInMethodsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.SignInMethod, len(methods))
	for i, m := range methods {
		if m.Email != nil {
			out[i].Email = gen.NewOptString(*m.Email)
		}
		out[i].ID = m.ID
		out[i].ProviderKind = gen.SignInMethodKind(m.ProviderKind)
		out[i].EmailVerified = m.EmailVerified
		out[i].CreatedAt = m.CreatedAt.UTC()
		out[i].LastUsedAt = m.LastUsedAt.UTC()
	}
	return &gen.ListSignInMethodsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// StartIdentityLink redirects the browser to the provider that attaches a method to the signed-in
// user.
func (h *Handler) StartIdentityLink(ctx context.Context, params gen.StartIdentityLinkParams) (gen.StartIdentityLinkRes, error) {
	p, err := person(ctx)
	if err != nil {
		return api.Fail[gen.StartIdentityLinkRes](ctx, h.errs, err), nil
	}
	location, err := h.svc.StartLink(ctx, p, string(params.ProviderID), params.ReturnTo.String(), params.CodeChallenge)
	if err != nil {
		return api.Fail[gen.StartIdentityLinkRes](ctx, h.errs, err), nil
	}
	return &gen.StartIdentityLinkFound{Location: gen.NewOptString(location), XTraceID: api.TraceID(ctx)}, nil
}

// FinishIdentityLink attaches the method a link code names to the signed-in user.
func (h *Handler) FinishIdentityLink(ctx context.Context, req *gen.IdentityLinkFinishRequest) (gen.FinishIdentityLinkRes, error) {
	p, err := person(ctx)
	if err != nil {
		return api.Fail[gen.FinishIdentityLinkRes](ctx, h.errs, err), nil
	}
	if err := h.svc.FinishLink(ctx, p, req.Code, req.CodeVerifier); err != nil {
		return api.Fail[gen.FinishIdentityLinkRes](ctx, h.errs, err), nil
	}
	return &gen.FinishIdentityLinkNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// RemoveSignInMethod removes one of the signed-in user's methods.
func (h *Handler) RemoveSignInMethod(ctx context.Context, params gen.RemoveSignInMethodParams) (gen.RemoveSignInMethodRes, error) {
	p, err := person(ctx)
	if err != nil {
		return api.Fail[gen.RemoveSignInMethodRes](ctx, h.errs, err), nil
	}
	if err := h.svc.RemoveSignInMethod(ctx, p, params.IdentityID); err != nil {
		return api.Fail[gen.RemoveSignInMethodRes](ctx, h.errs, err), nil
	}
	return &gen.RemoveSignInMethodNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// DeleteMe deletes the signed-in user's empty account.
func (h *Handler) DeleteMe(ctx context.Context) (gen.DeleteMeRes, error) {
	p, err := person(ctx)
	if err != nil {
		return api.Fail[gen.DeleteMeRes](ctx, h.errs, err), nil
	}
	if err := h.svc.DeleteAccount(ctx, p); err != nil {
		return api.Fail[gen.DeleteMeRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteMeNoContent{XTraceID: api.TraceID(ctx)}, nil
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
