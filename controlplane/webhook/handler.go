package webhook

import (
	"context"
	"uuid"

	googleuuid "github.com/google/uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the webhook endpoint operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler { return &Handler{svc: svc, errs: errs} }

// ListWebhookEndpoints returns one page of the workspace's webhook endpoints, without secrets.
func (h *Handler) ListWebhookEndpoints(ctx context.Context, params gen.ListWebhookEndpointsParams) (gen.ListWebhookEndpointsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListWebhookEndpointsRes](ctx, h.errs, err), nil
	}
	page, err := ParsePage(t, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListWebhookEndpointsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, page)
	if err != nil {
		return api.Fail[gen.ListWebhookEndpointsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, cursor)
	if err != nil {
		return api.Fail[gen.ListWebhookEndpointsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.WebhookEndpoint, len(rows))
	for i, row := range rows {
		out[i] = toAPI(row)
	}
	res := &gen.ListWebhookEndpointsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Previous != "" {
		res.XPreviousPageToken = gen.NewOptString(tokens.Previous)
	}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	if tokens.Last != "" {
		res.XLastPageToken = gen.NewOptString(tokens.Last)
	}
	return res, nil
}

// CreateWebhookEndpoint adds an endpoint, with its signing secret shown exactly once.
func (h *Handler) CreateWebhookEndpoint(ctx context.Context, req *gen.CreateWebhookEndpointRequest, params gen.CreateWebhookEndpointParams) (gen.CreateWebhookEndpointRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateWebhookEndpointRes](ctx, h.errs, err), nil
	}
	issued, err := h.svc.Create(ctx, t, CreateInput{
		WebhookRef: req.WebhookRef, DisplayName: req.DisplayName, TargetURL: req.TargetURL,
	})
	if err != nil {
		return api.Fail[gen.CreateWebhookEndpointRes](ctx, h.errs, err), nil
	}
	return &gen.IssuedWebhookEndpointHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/webhook-endpoints/" + issued.Endpoint.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: toIssuedAPI(issued),
	}, nil
}

// GetWebhookEndpoint returns the workspace's endpoint.
func (h *Handler) GetWebhookEndpoint(ctx context.Context, params gen.GetWebhookEndpointParams) (gen.GetWebhookEndpointRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetWebhookEndpointRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.Get(ctx, t, googleuuid.UUID(params.EndpointID))
	if err != nil {
		return api.Fail[gen.GetWebhookEndpointRes](ctx, h.errs, err), nil
	}
	return &gen.WebhookEndpointHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(row)}, nil
}

// GetWebhookEndpointByRef returns the workspace's endpoint by its reference.
func (h *Handler) GetWebhookEndpointByRef(ctx context.Context, params gen.GetWebhookEndpointByRefParams) (gen.GetWebhookEndpointByRefRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetWebhookEndpointByRefRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.GetByRef(ctx, t, params.WebhookRef)
	if err != nil {
		return api.Fail[gen.GetWebhookEndpointByRefRes](ctx, h.errs, err), nil
	}
	return &gen.WebhookEndpointHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(row)}, nil
}

// UpdateWebhookEndpoint replaces the endpoint's writable configuration.
func (h *Handler) UpdateWebhookEndpoint(ctx context.Context, req *gen.UpdateWebhookEndpointRequest, params gen.UpdateWebhookEndpointParams) (gen.UpdateWebhookEndpointRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.UpdateWebhookEndpointRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.Update(ctx, t, googleuuid.UUID(params.EndpointID), UpdateInput{
		DisplayName: req.DisplayName, TargetURL: req.TargetURL,
	})
	if err != nil {
		return api.Fail[gen.UpdateWebhookEndpointRes](ctx, h.errs, err), nil
	}
	return &gen.WebhookEndpointHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(row)}, nil
}

// DeleteWebhookEndpoint removes the endpoint and queues its secrets for deletion.
func (h *Handler) DeleteWebhookEndpoint(ctx context.Context, params gen.DeleteWebhookEndpointParams) (gen.DeleteWebhookEndpointRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteWebhookEndpointRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Delete(ctx, t, googleuuid.UUID(params.EndpointID)); err != nil {
		return api.Fail[gen.DeleteWebhookEndpointRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteWebhookEndpointNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// SetWebhookEndpointActive replaces the endpoint's active state.
func (h *Handler) SetWebhookEndpointActive(ctx context.Context, req *gen.SetIntegrationActiveRequest, params gen.SetWebhookEndpointActiveParams) (gen.SetWebhookEndpointActiveRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.SetWebhookEndpointActiveRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.SetActive(ctx, t, googleuuid.UUID(params.EndpointID), req.IsActive)
	if err != nil {
		return api.Fail[gen.SetWebhookEndpointActiveRes](ctx, h.errs, err), nil
	}
	return &gen.WebhookEndpointHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(row)}, nil
}

// RotateWebhookEndpointSecret replaces the signing secret, shown exactly once.
func (h *Handler) RotateWebhookEndpointSecret(ctx context.Context, params gen.RotateWebhookEndpointSecretParams) (gen.RotateWebhookEndpointSecretRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.RotateWebhookEndpointSecretRes](ctx, h.errs, err), nil
	}
	issued, err := h.svc.RotateSecret(ctx, t, googleuuid.UUID(params.EndpointID))
	if err != nil {
		return api.Fail[gen.RotateWebhookEndpointSecretRes](ctx, h.errs, err), nil
	}
	return &gen.RotateWebhookEndpointSecretOKHeaders{XTraceID: api.TraceID(ctx), Response: toIssuedAPI(issued)}, nil
}

// SetWebhookEndpointCredential stores the credential calls to the endpoint carry.
func (h *Handler) SetWebhookEndpointCredential(ctx context.Context, req *gen.SetWebhookEndpointCredentialRequest, params gen.SetWebhookEndpointCredentialParams) (gen.SetWebhookEndpointCredentialRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.SetWebhookEndpointCredentialRes](ctx, h.errs, err), nil
	}
	header, _ := req.Header.Get()
	row, err := h.svc.SetCredential(ctx, t, googleuuid.UUID(params.EndpointID), CredentialInput{
		Header: header, Value: req.Value,
	})
	if err != nil {
		return api.Fail[gen.SetWebhookEndpointCredentialRes](ctx, h.errs, err), nil
	}
	return &gen.WebhookEndpointHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(row)}, nil
}

// DeleteWebhookEndpointCredential removes the endpoint's credential, so calls are signed again.
func (h *Handler) DeleteWebhookEndpointCredential(ctx context.Context, params gen.DeleteWebhookEndpointCredentialParams) (gen.DeleteWebhookEndpointCredentialRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteWebhookEndpointCredentialRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.DeleteCredential(ctx, t, googleuuid.UUID(params.EndpointID))
	if err != nil {
		return api.Fail[gen.DeleteWebhookEndpointCredentialRes](ctx, h.errs, err), nil
	}
	return &gen.WebhookEndpointHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(row)}, nil
}

// toAPI is an endpoint as the API shows it, without its secret.
func toAPI(row db.WebhookEndpoint) gen.WebhookEndpoint {
	out := gen.WebhookEndpoint{
		ID: uuid.UUID(row.ID), TenantID: uuid.UUID(row.TenantID), WebhookRef: row.WebhookRef,
		DisplayName: row.DisplayName, TargetURL: row.TargetUrl, SigningKid: row.SigningKid,
		HasSigningSecret: row.SecretPresent, IsActive: row.IsActive,
		CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(),
	}
	if row.CredentialHeader != nil {
		out.CredentialHeader = gen.NewOptString(*row.CredentialHeader)
	}
	return out
}

// toIssuedAPI is an endpoint with the signing secret create or rotation returned once.
func toIssuedAPI(issued Issued) gen.IssuedWebhookEndpoint {
	row := issued.Endpoint
	out := gen.IssuedWebhookEndpoint{
		ID: uuid.UUID(row.ID), TenantID: uuid.UUID(row.TenantID), WebhookRef: row.WebhookRef,
		DisplayName: row.DisplayName, TargetURL: row.TargetUrl, SigningKid: row.SigningKid,
		HasSigningSecret: row.SecretPresent, IsActive: row.IsActive,
		CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(),
		SigningSecret: issued.Secret,
	}
	if row.CredentialHeader != nil {
		out.CredentialHeader = gen.NewOptString(*row.CredentialHeader)
	}
	return out
}
