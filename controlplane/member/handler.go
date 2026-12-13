// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package member

import (
	"context"
	"errors"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
)

// errNoPrincipal is an operation that reached its handler without the security handler.
var errNoPrincipal = errors.New("member: the operation's principal was not resolved")

// Handler answers the member operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// ListMembers returns one page of the workspace's members in the order they joined.
func (h *Handler) ListMembers(ctx context.Context, params gen.ListMembersParams) (gen.ListMembersRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListMembersRes](ctx, h.errs, err), nil
	}
	page, err := api.ParsePage(params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""), "members/"+t.ID.String(), 2, false)
	if err != nil {
		return api.Fail[gen.ListMembersRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, page)
	if err != nil {
		return api.Fail[gen.ListMembersRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, Cursor)
	if err != nil {
		return api.Fail[gen.ListMembersRes](ctx, h.errs, err), nil
	}
	out := make([]gen.Member, len(rows))
	for i, row := range rows {
		out[i] = toAPI(row)
	}
	res := &gen.ListMembersOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// ReplaceMember changes a member's role.
func (h *Handler) ReplaceMember(ctx context.Context, req *gen.ReplaceMemberRequest, params gen.ReplaceMemberParams) (gen.ReplaceMemberRes, error) {
	t, actor, err := caller(ctx)
	if err != nil {
		return api.Fail[gen.ReplaceMemberRes](ctx, h.errs, err), nil
	}
	m, err := h.svc.ReplaceRole(ctx, t, actor, params.UserID, identity.Role(req.Role))
	if err != nil {
		return api.Fail[gen.ReplaceMemberRes](ctx, h.errs, err), nil
	}
	return &gen.MemberHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(m)}, nil
}

// DeleteMember removes a member.
func (h *Handler) DeleteMember(ctx context.Context, params gen.DeleteMemberParams) (gen.DeleteMemberRes, error) {
	t, actor, err := caller(ctx)
	if err != nil {
		return api.Fail[gen.DeleteMemberRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Remove(ctx, t, actor, params.UserID); err != nil {
		return api.Fail[gen.DeleteMemberRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteMemberNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// caller is the operation's workspace and principal.
func caller(ctx context.Context) (tenant.Tenant, identity.Principal, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return tenant.Tenant{}, identity.Principal{}, err
	}
	p, ok := identity.FromContext(ctx)
	if !ok {
		return tenant.Tenant{}, identity.Principal{}, errNoPrincipal
	}
	return t, p, nil
}

// toAPI is a member as the API shows it.
func toAPI(m Member) gen.Member {
	out := gen.Member{UserID: m.UserID, DisplayName: m.DisplayName, Role: gen.MemberRole(m.Role), JoinedAt: m.JoinedAt.UTC()}
	if m.Email != nil {
		out.Email = gen.NewOptString(*m.Email)
	}
	return out
}
