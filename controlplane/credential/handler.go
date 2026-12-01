package credential

import (
	"context"
	stduuid "uuid"

	"github.com/google/uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the listener credential operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler { return &Handler{svc: svc, errs: errs} }

// ListListenerCredentials returns one page of a listener's credentials, without secret material.
func (h *Handler) ListListenerCredentials(ctx context.Context, params gen.ListListenerCredentialsParams) (gen.ListListenerCredentialsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListListenerCredentialsRes](ctx, h.errs, err), nil
	}
	listenerID := uuid.UUID(params.ListenerID)
	page, err := api.ParsePage(params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""), pageKey(t, listenerID), 1, false)
	if err != nil {
		return api.Fail[gen.ListListenerCredentialsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, listenerID, page)
	if err != nil {
		return api.Fail[gen.ListListenerCredentialsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(row db.ListenerCredential) []string { return []string{row.ID.String()} })
	if err != nil {
		return api.Fail[gen.ListListenerCredentialsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.ListenerCredential, len(rows))
	for i, row := range rows {
		out[i] = toAPI(row)
	}
	res := &gen.ListListenerCredentialsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// CreateListenerCredential issues a credential, with its secret shown exactly once.
func (h *Handler) CreateListenerCredential(ctx context.Context, params gen.CreateListenerCredentialParams) (gen.CreateListenerCredentialRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateListenerCredentialRes](ctx, h.errs, err), nil
	}
	issued, err := h.svc.Create(ctx, t, uuid.UUID(params.ListenerID))
	if err != nil {
		return api.Fail[gen.CreateListenerCredentialRes](ctx, h.errs, err), nil
	}
	row := issued.Credential
	return &gen.IssuedListenerCredentialHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/listeners/" + row.ListenerID.String() + "/credentials/" + row.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: gen.IssuedListenerCredential{
			ID: stduuid.UUID(row.ID), TenantID: stduuid.UUID(row.TenantID), ListenerID: stduuid.UUID(row.ListenerID),
			Username: row.Username, Secret: issued.Secret,
		},
	}, nil
}

// DeleteListenerCredential removes a credential from the workspace's listener.
func (h *Handler) DeleteListenerCredential(ctx context.Context, params gen.DeleteListenerCredentialParams) (gen.DeleteListenerCredentialRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteListenerCredentialRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Delete(ctx, t, uuid.UUID(params.ListenerID), uuid.UUID(params.CredentialID)); err != nil {
		return api.Fail[gen.DeleteListenerCredentialRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteListenerCredentialNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// pageKey binds a credential list's page tokens to the workspace and listener they were issued for.
func pageKey(t tenant.Tenant, listenerID uuid.UUID) string {
	return "listener-credentials/" + t.ID.String() + "/" + listenerID.String()
}

// toAPI is a credential as the API shows it, without its hash.
func toAPI(row db.ListenerCredential) gen.ListenerCredential {
	return gen.ListenerCredential{
		ID: stduuid.UUID(row.ID), TenantID: stduuid.UUID(row.TenantID),
		ListenerID: stduuid.UUID(row.ListenerID), Username: row.Username,
	}
}
