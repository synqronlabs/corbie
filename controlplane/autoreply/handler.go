package autoreply

import (
	"context"
	stduuid "uuid"

	"github.com/google/uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/mail/autoreplytmpl"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the auto-reply template operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// ListAutoReplyTemplates returns one page of the workspace's templates in reference order.
func (h *Handler) ListAutoReplyTemplates(ctx context.Context, params gen.ListAutoReplyTemplatesParams) (gen.ListAutoReplyTemplatesRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListAutoReplyTemplatesRes](ctx, h.errs, err), nil
	}
	page, err := ParsePage(t, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListAutoReplyTemplatesRes](ctx, h.errs, err), nil
	}
	templates, err := h.svc.List(ctx, t, page)
	if err != nil {
		return api.Fail[gen.ListAutoReplyTemplatesRes](ctx, h.errs, err), nil
	}
	templates, tokens, err := api.Paginate(templates, page, func(tpl Template) []string {
		return []string{tpl.Row.TemplateRef, tpl.Row.ID.String()}
	})
	if err != nil {
		return api.Fail[gen.ListAutoReplyTemplatesRes](ctx, h.errs, err), nil
	}
	out := make([]gen.AutoReplyTemplate, len(templates))
	for i, tpl := range templates {
		out[i] = toAPI(tpl)
	}
	res := &gen.ListAutoReplyTemplatesOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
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

// CreateAutoReplyTemplate stores a template after validation and the quota check.
func (h *Handler) CreateAutoReplyTemplate(ctx context.Context, req *gen.CreateAutoReplyTemplateRequest, params gen.CreateAutoReplyTemplateParams) (gen.CreateAutoReplyTemplateRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateAutoReplyTemplateRes](ctx, h.errs, err), nil
	}
	tpl, err := h.svc.Create(ctx, t, CreateInput{TemplateRef: req.TemplateRef, Content: contentOf(req)})
	if err != nil {
		return api.Fail[gen.CreateAutoReplyTemplateRes](ctx, h.errs, err), nil
	}
	return &gen.AutoReplyTemplateHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/auto-reply-templates/" + tpl.Row.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: toAPI(tpl),
	}, nil
}

// GetAutoReplyTemplate returns the workspace's template by ID.
func (h *Handler) GetAutoReplyTemplate(ctx context.Context, params gen.GetAutoReplyTemplateParams) (gen.GetAutoReplyTemplateRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetAutoReplyTemplateRes](ctx, h.errs, err), nil
	}
	tpl, err := h.svc.Get(ctx, t, uuid.UUID(params.TemplateID))
	if err != nil {
		return api.Fail[gen.GetAutoReplyTemplateRes](ctx, h.errs, err), nil
	}
	return &gen.GetAutoReplyTemplateByRefOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(tpl)}, nil
}

// GetAutoReplyTemplateByRef returns the workspace's template by its immutable reference.
func (h *Handler) GetAutoReplyTemplateByRef(ctx context.Context, params gen.GetAutoReplyTemplateByRefParams) (gen.GetAutoReplyTemplateByRefRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetAutoReplyTemplateByRefRes](ctx, h.errs, err), nil
	}
	tpl, err := h.svc.GetByRef(ctx, t, params.TemplateRef)
	if err != nil {
		return api.Fail[gen.GetAutoReplyTemplateByRefRes](ctx, h.errs, err), nil
	}
	return &gen.GetAutoReplyTemplateByRefOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(tpl)}, nil
}

// GetAutoReplyTemplateContent returns the stored content the listener will render.
func (h *Handler) GetAutoReplyTemplateContent(ctx context.Context, params gen.GetAutoReplyTemplateContentParams) (gen.GetAutoReplyTemplateContentRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetAutoReplyTemplateContentRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.Content(ctx, t, uuid.UUID(params.TemplateID))
	if err != nil {
		return api.Fail[gen.GetAutoReplyTemplateContentRes](ctx, h.errs, err), nil
	}
	content, err := toAPIContent(row)
	if err != nil {
		return api.Fail[gen.GetAutoReplyTemplateContentRes](ctx, h.errs, err), nil
	}
	return &gen.AutoReplyTemplateContentHeaders{
		CacheControl: gen.NewOptString("no-store"),
		XTraceID:     api.TraceID(ctx),
		Response:     content,
	}, nil
}

// UpdateAutoReplyTemplate replaces the template's writable content; its reference does not change.
func (h *Handler) UpdateAutoReplyTemplate(ctx context.Context, req *gen.UpdateAutoReplyTemplateRequest, params gen.UpdateAutoReplyTemplateParams) (gen.UpdateAutoReplyTemplateRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.UpdateAutoReplyTemplateRes](ctx, h.errs, err), nil
	}
	tpl, err := h.svc.Update(ctx, t, uuid.UUID(params.TemplateID), updateContentOf(req))
	if err != nil {
		return api.Fail[gen.UpdateAutoReplyTemplateRes](ctx, h.errs, err), nil
	}
	return &gen.GetAutoReplyTemplateByRefOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(tpl)}, nil
}

// SetAutoReplyTemplateActive activates or deactivates the template.
func (h *Handler) SetAutoReplyTemplateActive(ctx context.Context, req *gen.SetAutoReplyTemplateActiveRequest, params gen.SetAutoReplyTemplateActiveParams) (gen.SetAutoReplyTemplateActiveRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.SetAutoReplyTemplateActiveRes](ctx, h.errs, err), nil
	}
	tpl, err := h.svc.SetActive(ctx, t, uuid.UUID(params.TemplateID), req.IsActive)
	if err != nil {
		return api.Fail[gen.SetAutoReplyTemplateActiveRes](ctx, h.errs, err), nil
	}
	return &gen.GetAutoReplyTemplateByRefOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(tpl)}, nil
}

// DeleteAutoReplyTemplate removes the workspace's template.
func (h *Handler) DeleteAutoReplyTemplate(ctx context.Context, params gen.DeleteAutoReplyTemplateParams) (gen.DeleteAutoReplyTemplateRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteAutoReplyTemplateRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Delete(ctx, t, uuid.UUID(params.TemplateID)); err != nil {
		return api.Fail[gen.DeleteAutoReplyTemplateRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteAutoReplyTemplateNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// contentOf is a create request's writable content.
func contentOf(req *gen.CreateAutoReplyTemplateRequest) Content {
	return Content{
		DisplayName: req.DisplayName, FromAddress: req.FromAddress, Subject: req.Subject,
		TextBody: optNil(req.TextBody), HTMLBody: optNil(req.HTMLBody), Headers: headersOf(req.Headers),
	}
}

// updateContentOf is an update request's writable content.
func updateContentOf(req *gen.UpdateAutoReplyTemplateRequest) Content {
	return Content{
		DisplayName: req.DisplayName, FromAddress: req.FromAddress, Subject: req.Subject,
		TextBody: nilOf(req.TextBody), HTMLBody: nilOf(req.HTMLBody), Headers: headersOf(req.Headers),
	}
}

// optNil is an optional nullable body as a pointer; absent and null are both nil.
func optNil(value gen.OptNilString) *string {
	if body, ok := value.Get(); ok {
		return &body
	}
	return nil
}

// nilOf is a nullable body as a pointer; null is nil.
func nilOf(value gen.NilString) *string {
	if body, ok := value.Get(); ok {
		return &body
	}
	return nil
}

// headersOf is the request's headers as the template library's type.
func headersOf(in []gen.AutoReplyTemplateHeader) []autoreplytmpl.Header {
	out := make([]autoreplytmpl.Header, len(in))
	for i, header := range in {
		out[i] = autoreplytmpl.Header{Name: header.Name, Value: header.Value}
	}
	return out
}

// toAPI is the template as the API shows it, with its content masked.
func toAPI(tpl Template) gen.AutoReplyTemplate {
	return gen.AutoReplyTemplate{
		ID: stduuid.UUID(tpl.Row.ID), TenantID: stduuid.UUID(tpl.Row.TenantID),
		TemplateRef: tpl.Row.TemplateRef, DisplayName: tpl.Row.DisplayName,
		FromAddress: tpl.Row.FromAddress, IsActive: boolValue(tpl.Row.IsActive),
		Content: gen.AutoReplyTemplateContentSummary{
			Subject: toAPIField(tpl.Summary.Subject), TextBody: toAPIField(tpl.Summary.TextBody),
			HTMLBody: toAPIField(tpl.Summary.HTMLBody), HeaderCount: tpl.Summary.HeaderCount,
		},
		SenderReadiness: gen.AutoReplySenderReadiness{
			Ready: tpl.SenderReadiness.Ready, Status: gen.AutoReplySenderReadinessStatus(tpl.SenderReadiness.Status),
		},
	}
}

// toAPIField is one masked field.
func toAPIField(field MaskedField) gen.MaskedTemplateField {
	return gen.MaskedTemplateField{Present: field.Present, Length: field.Length}
}

// toAPIContent is the stored content exactly as the listener renders it.
func toAPIContent(row db.AutoReplyTemplate) (gen.AutoReplyTemplateContent, error) {
	headers, err := decodeHeaders(row.Headers)
	if err != nil {
		return gen.AutoReplyTemplateContent{}, err
	}
	out := gen.AutoReplyTemplateContent{
		Subject: row.Subject,
		Headers: make([]gen.AutoReplyTemplateHeader, 0, len(headers)),
	}
	if row.TextBody != nil {
		out.TextBody = gen.NewNilString(*row.TextBody)
	}
	if row.HtmlBody != nil {
		out.HTMLBody = gen.NewNilString(*row.HtmlBody)
	}
	for _, header := range headers {
		out.Headers = append(out.Headers, gen.AutoReplyTemplateHeader{Name: header.Name, Value: header.Value})
	}
	return out, nil
}

// boolValue is a nullable boolean column as a boolean.
func boolValue(value *bool) bool {
	return value != nil && *value
}
