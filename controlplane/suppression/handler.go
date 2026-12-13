// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package suppression

import (
	"context"
	"net/url"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the suppression and global suppression operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// CreateTenantSuppression adds a manual suppression to the workspace.
func (h *Handler) CreateTenantSuppression(ctx context.Context, req *gen.CreateTenantSuppressionRequest, params gen.CreateTenantSuppressionParams) (gen.CreateTenantSuppressionRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateTenantSuppressionRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.CreateTenant(ctx, t, req.EmailAddress, reasonPtr(req.Reason.Get()))
	if err != nil {
		return api.Fail[gen.CreateTenantSuppressionRes](ctx, h.errs, err), nil
	}
	return &gen.TenantSuppressionHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/suppressions/" + url.PathEscape(row.EmailAddress)),
		XTraceID: api.TraceID(ctx),
		Response: toTenantAPI(row),
	}, nil
}

// ListTenantSuppressions returns one page of the workspace's suppressions.
func (h *Handler) ListTenantSuppressions(ctx context.Context, params gen.ListTenantSuppressionsParams) (gen.ListTenantSuppressionsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListTenantSuppressionsRes](ctx, h.errs, err), nil
	}
	filter := tenantFilter(params)
	page, err := ParseTenantPage(t, filter, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListTenantSuppressionsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListTenant(ctx, t, filter, page)
	if err != nil {
		return api.Fail[gen.ListTenantSuppressionsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, Cursor)
	if err != nil {
		return api.Fail[gen.ListTenantSuppressionsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.TenantSuppression, len(rows))
	for i, row := range rows {
		out[i] = toTenantAPI(row)
	}
	res := &gen.ListTenantSuppressionsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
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

// GetTenantSuppression returns the workspace's suppression for an address.
func (h *Handler) GetTenantSuppression(ctx context.Context, params gen.GetTenantSuppressionParams) (gen.GetTenantSuppressionRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetTenantSuppressionRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.GetTenant(ctx, t, params.EmailAddress)
	if err != nil {
		return api.Fail[gen.GetTenantSuppressionRes](ctx, h.errs, err), nil
	}
	return &gen.GetTenantSuppressionOKHeaders{XTraceID: api.TraceID(ctx), Response: toTenantAPI(row)}, nil
}

// UpdateTenantSuppression replaces a manual suppression's reason; a null reason clears it.
func (h *Handler) UpdateTenantSuppression(ctx context.Context, req *gen.UpdateTenantSuppressionRequest, params gen.UpdateTenantSuppressionParams) (gen.UpdateTenantSuppressionRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.UpdateTenantSuppressionRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.UpdateTenant(ctx, t, params.EmailAddress, reasonPtr(req.Reason.Get()))
	if err != nil {
		return api.Fail[gen.UpdateTenantSuppressionRes](ctx, h.errs, err), nil
	}
	return &gen.GetTenantSuppressionOKHeaders{XTraceID: api.TraceID(ctx), Response: toTenantAPI(row)}, nil
}

// DeleteTenantSuppression removes a manual suppression.
func (h *Handler) DeleteTenantSuppression(ctx context.Context, params gen.DeleteTenantSuppressionParams) (gen.DeleteTenantSuppressionRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteTenantSuppressionRes](ctx, h.errs, err), nil
	}
	if err := h.svc.DeleteTenant(ctx, t, params.EmailAddress); err != nil {
		return api.Fail[gen.DeleteTenantSuppressionRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteTenantSuppressionNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// CreateGlobalSuppression adds a platform-wide suppression.
func (h *Handler) CreateGlobalSuppression(ctx context.Context, req *gen.CreateGlobalSuppressionRequest) (gen.CreateGlobalSuppressionRes, error) {
	row, err := h.svc.CreateGlobal(ctx, req.EmailAddress, reasonPtr(req.Reason.Get()))
	if err != nil {
		return api.Fail[gen.CreateGlobalSuppressionRes](ctx, h.errs, err), nil
	}
	return &gen.GlobalSuppressionHeaders{
		Location: gen.NewOptString("/v1/platform/global-suppressions/" + url.PathEscape(row.EmailAddress)),
		XTraceID: api.TraceID(ctx),
		Response: toGlobalAPI(row),
	}, nil
}

// ListGlobalSuppressions returns one page of the platform's suppressions.
func (h *Handler) ListGlobalSuppressions(ctx context.Context, params gen.ListGlobalSuppressionsParams) (gen.ListGlobalSuppressionsRes, error) {
	page, err := ParseGlobalPage(params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListGlobalSuppressionsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListGlobal(ctx, page)
	if err != nil {
		return api.Fail[gen.ListGlobalSuppressionsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, GlobalCursor)
	if err != nil {
		return api.Fail[gen.ListGlobalSuppressionsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.GlobalSuppression, len(rows))
	for i, row := range rows {
		out[i] = toGlobalAPI(row)
	}
	res := &gen.ListGlobalSuppressionsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// GetGlobalSuppression returns a platform-wide suppression for an address.
func (h *Handler) GetGlobalSuppression(ctx context.Context, params gen.GetGlobalSuppressionParams) (gen.GetGlobalSuppressionRes, error) {
	row, err := h.svc.GetGlobal(ctx, params.EmailAddress)
	if err != nil {
		return api.Fail[gen.GetGlobalSuppressionRes](ctx, h.errs, err), nil
	}
	return &gen.GetGlobalSuppressionOKHeaders{XTraceID: api.TraceID(ctx), Response: toGlobalAPI(row)}, nil
}

// UpdateGlobalSuppression replaces a global suppression's reason; a null reason clears it.
func (h *Handler) UpdateGlobalSuppression(ctx context.Context, req *gen.UpdateGlobalSuppressionRequest, params gen.UpdateGlobalSuppressionParams) (gen.UpdateGlobalSuppressionRes, error) {
	row, err := h.svc.UpdateGlobal(ctx, params.EmailAddress, reasonPtr(req.Reason.Get()))
	if err != nil {
		return api.Fail[gen.UpdateGlobalSuppressionRes](ctx, h.errs, err), nil
	}
	return &gen.GetGlobalSuppressionOKHeaders{XTraceID: api.TraceID(ctx), Response: toGlobalAPI(row)}, nil
}

// DeleteGlobalSuppression removes a platform-wide suppression.
func (h *Handler) DeleteGlobalSuppression(ctx context.Context, params gen.DeleteGlobalSuppressionParams) (gen.DeleteGlobalSuppressionRes, error) {
	if err := h.svc.DeleteGlobal(ctx, params.EmailAddress); err != nil {
		return api.Fail[gen.DeleteGlobalSuppressionRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteGlobalSuppressionNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// reasonPtr turns a contract reason into the nil-able value the service normalizes. A null or
// omitted reason is nil.
func reasonPtr[T ~string](value T, ok bool) *string {
	if !ok {
		return nil
	}
	text := string(value)
	return &text
}

// tenantFilter is a tenant list's query parameters as a Filter.
func tenantFilter(params gen.ListTenantSuppressionsParams) Filter {
	var f Filter
	if q, ok := params.Q.Get(); ok {
		f.Search = &q
	}
	if value, ok := params.Reason.Get(); ok {
		reason := string(value)
		f.Reason = &reason
	}
	return f
}

// toTenantAPI is a tenant suppression as the API shows it. A row with a source was written by
// feedback and is system-managed.
func toTenantAPI(row db.TenantSuppressionList) gen.TenantSuppression {
	out := gen.TenantSuppression{
		TenantID:              row.TenantID,
		EmailAddress:          row.EmailAddress,
		CanonicalEmailAddress: row.CanonicalEmailAddress,
		SystemManaged:         gen.NewOptBool(row.Source != nil),
		FeedbackCount:         gen.NewOptInt64(row.FeedbackCount),
	}
	if row.Reason != nil {
		out.Reason = gen.NewOptSuppressionReason(gen.SuppressionReason(*row.Reason))
	}
	if row.Source != nil {
		out.Source = gen.NewOptNilString(*row.Source)
	}
	if row.AddedAt.Valid {
		out.AddedAt = gen.NewOptDateTime(row.AddedAt.Time.UTC())
	}
	if row.LastFeedbackAt.Valid {
		out.LastFeedbackAt = gen.NewOptNilDateTime(row.LastFeedbackAt.Time.UTC())
	}
	if !row.UpdatedAt.IsZero() {
		out.UpdatedAt = gen.NewOptDateTime(row.UpdatedAt.UTC())
	}
	return out
}

// toGlobalAPI is a global suppression as the API shows it. A global suppression has no workspace
// and always reports its reason, null when it has none.
func toGlobalAPI(row db.GlobalSuppressionList) gen.GlobalSuppression {
	out := gen.GlobalSuppression{
		EmailAddress: row.EmailAddress, CanonicalEmailAddress: row.CanonicalEmailAddress,
	}
	if row.Reason == nil {
		out.Reason.SetToNull()
	} else {
		out.Reason.SetTo(gen.GlobalSuppressionReason(*row.Reason))
	}
	return out
}
