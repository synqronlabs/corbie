package invite

import (
	"context"
	"errors"
	"time"
	stduuid "uuid"

	"github.com/google/uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// errNoPrincipal is an operation that reached its handler without the security handler.
var errNoPrincipal = errors.New("invite: the operation's principal was not resolved")

// Handler answers the invite operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// ListInvites returns one page of the workspace's invites, newest first.
func (h *Handler) ListInvites(ctx context.Context, params gen.ListInvitesParams) (gen.ListInvitesRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListInvitesRes](ctx, h.errs, err), nil
	}
	page, err := api.ParsePage(params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""), "invites/"+t.ID.String(), 2, false)
	if err != nil {
		return api.Fail[gen.ListInvitesRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, page)
	if err != nil {
		return api.Fail[gen.ListInvitesRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, Cursor)
	if err != nil {
		return api.Fail[gen.ListInvitesRes](ctx, h.errs, err), nil
	}
	now := h.svc.now()
	out := make([]gen.Invite, len(rows))
	for i, row := range rows {
		out[i] = toAPI(row, now)
	}
	res := &gen.ListInvitesOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// CreateInvite invites an email address and queues its mail.
func (h *Handler) CreateInvite(ctx context.Context, req *gen.CreateInviteRequest, params gen.CreateInviteParams) (gen.CreateInviteRes, error) {
	t, p, err := caller(ctx)
	if err != nil {
		return api.Fail[gen.CreateInviteRes](ctx, h.errs, err), nil
	}
	inv, err := h.svc.Create(ctx, t, p, req.Email, identity.Role(req.Role))
	if err != nil {
		return api.Fail[gen.CreateInviteRes](ctx, h.errs, err), nil
	}
	return &gen.InviteHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/invites/" + inv.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: toAPI(inv, h.svc.now()),
	}, nil
}

// RevokeInvite revokes a pending invite.
func (h *Handler) RevokeInvite(ctx context.Context, params gen.RevokeInviteParams) (gen.RevokeInviteRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.RevokeInviteRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Revoke(ctx, t, uuid.UUID(params.InviteID)); err != nil {
		return api.Fail[gen.RevokeInviteRes](ctx, h.errs, err), nil
	}
	return &gen.RevokeInviteNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// ConfirmInvite confirms an acceptance that waits.
func (h *Handler) ConfirmInvite(ctx context.Context, params gen.ConfirmInviteParams) (gen.ConfirmInviteRes, error) {
	t, p, err := caller(ctx)
	if err != nil {
		return api.Fail[gen.ConfirmInviteRes](ctx, h.errs, err), nil
	}
	m, err := h.svc.Confirm(ctx, t, p, uuid.UUID(params.InviteID))
	if err != nil {
		return api.Fail[gen.ConfirmInviteRes](ctx, h.errs, err), nil
	}
	member := gen.Member{UserID: stduuid.UUID(m.UserID), DisplayName: m.DisplayName, Role: gen.MemberRole(m.Role), JoinedAt: m.CreatedAt.UTC()}
	if m.Email != nil {
		member.Email = gen.NewOptString(*m.Email)
	}
	return &gen.MemberHeaders{XTraceID: api.TraceID(ctx), Response: member}, nil
}

// AcceptInvite accepts the invite the mailed token names.
func (h *Handler) AcceptInvite(ctx context.Context, params gen.AcceptInviteParams) (gen.AcceptInviteRes, error) {
	p, ok := identity.FromContext(ctx)
	if !ok || p.Kind != identity.Human {
		return api.Fail[gen.AcceptInviteRes](ctx, h.errs, errNoPrincipal), nil
	}
	accepted, err := h.svc.Accept(ctx, p, params.InviteToken)
	if err != nil {
		return api.Fail[gen.AcceptInviteRes](ctx, h.errs, err), nil
	}
	status := gen.InviteAcceptanceStatusAccepted
	if accepted.Outcome == Awaiting {
		status = gen.InviteAcceptanceStatusAwaitingConfirmation
	}
	return &gen.InviteAcceptanceHeaders{XTraceID: api.TraceID(ctx), Response: gen.InviteAcceptance{
		Status:     status,
		Membership: gen.Membership{TenantID: stduuid.UUID(accepted.TenantID), Slug: gen.TenantSlug(accepted.Slug), Role: gen.MemberRole(accepted.Role)},
	}}, nil
}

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

// toAPI is an invite as the API shows it, without any token.
func toAPI(inv db.WorkspaceInvite, now time.Time) gen.Invite {
	out := gen.Invite{
		ID: stduuid.UUID(inv.ID), Email: inv.Email, Role: gen.MemberRole(inv.Role), Status: gen.InviteStatus(Status(inv, now)),
		ExpiresAt: inv.ExpiresAt.UTC(), CreatedAt: inv.CreatedAt.UTC(),
	}
	if inv.AcceptedBy.Valid {
		out.AcceptedBy = gen.NewOptUUID(stduuid.UUID(inv.AcceptedBy.Bytes))
	}
	return out
}
