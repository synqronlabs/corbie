package domain

import (
	"context"
	stduuid "uuid"

	"github.com/google/uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// GetSendingDomainPolicy returns the domains the submission listener may send from.
func (h *Handler) GetSendingDomainPolicy(ctx context.Context, params gen.GetSendingDomainPolicyParams) (gen.GetSendingDomainPolicyRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetSendingDomainPolicyRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.Policy(ctx, t, uuid.UUID(params.ListenerID))
	if err != nil {
		return api.Fail[gen.GetSendingDomainPolicyRes](ctx, h.errs, err), nil
	}
	return &gen.SendingDomainPolicyHeaders{XTraceID: api.TraceID(ctx), Response: policyToAPI(params.ListenerID, rows)}, nil
}

// ReplaceSendingDomainPolicy replaces the domains the submission listener may send from.
func (h *Handler) ReplaceSendingDomainPolicy(ctx context.Context, req *gen.ReplaceSendingDomainPolicyRequest, params gen.ReplaceSendingDomainPolicyParams) (gen.ReplaceSendingDomainPolicyRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ReplaceSendingDomainPolicyRes](ctx, h.errs, err), nil
	}
	requested := make([]Grant, len(req.Grants))
	for i, grant := range req.Grants {
		requested[i] = Grant{DomainID: uuid.UUID(grant.DomainID), SubdomainScope: string(grant.SubdomainScope)}
	}
	rows, err := h.svc.ReplacePolicy(ctx, t, uuid.UUID(params.ListenerID), requested)
	if err != nil {
		return api.Fail[gen.ReplaceSendingDomainPolicyRes](ctx, h.errs, err), nil
	}
	return &gen.SendingDomainPolicyHeaders{XTraceID: api.TraceID(ctx), Response: policyToAPI(params.ListenerID, rows)}, nil
}

// ListDomainListenerGrants returns one page of the submission listeners that may send from the
// domain.
func (h *Handler) ListDomainListenerGrants(ctx context.Context, params gen.ListDomainListenerGrantsParams) (gen.ListDomainListenerGrantsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListDomainListenerGrantsRes](ctx, h.errs, err), nil
	}
	domainID := uuid.UUID(params.DomainID)
	page, err := ParseGrantsPage(t, domainID, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListDomainListenerGrantsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListenerGrants(ctx, t, domainID, page)
	if err != nil {
		return api.Fail[gen.ListDomainListenerGrantsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(r db.ListDomainSubmissionListenerGrantsV2Row) []string {
		return []string{r.ListenerDisplayName, r.ListenerID.String()}
	})
	if err != nil {
		return api.Fail[gen.ListDomainListenerGrantsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.DomainListenerGrant, len(rows))
	for i, row := range rows {
		out[i] = gen.DomainListenerGrant{
			ListenerID: stduuid.UUID(row.ListenerID), ListenerDisplayName: row.ListenerDisplayName,
			ListenerType: gen.DomainListenerGrantListenerType(row.ListenerType), StreamType: gen.DomainListenerGrantStreamType(row.StreamType),
			DomainStatus: gen.DomainStatus(text(row.DomainStatus)), SubdomainScope: gen.SendingDomainSubdomainScope(row.SubdomainScope),
		}
	}
	res := &gen.ListDomainListenerGrantsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// policyToAPI is a listener's sending-domain policy as the API shows it.
func policyToAPI(listenerID stduuid.UUID, rows []db.ListSubmissionListenerDomainGrantsRow) gen.SendingDomainPolicy {
	grants := make([]gen.SendingDomainPolicyGrant, len(rows))
	for i, row := range rows {
		grants[i] = gen.SendingDomainPolicyGrant{
			DomainID: stduuid.UUID(row.DomainID), DomainName: row.DomainName,
			DomainStatus: gen.DomainStatus(text(row.DomainStatus)), SubdomainScope: gen.SendingDomainSubdomainScope(row.SubdomainScope),
		}
	}
	return gen.SendingDomainPolicy{ListenerID: listenerID, Grants: grants}
}
