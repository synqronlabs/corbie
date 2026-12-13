// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package quota

import (
	"context"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// profilePageKey binds a profile list's page tokens to the list.
const profilePageKey = "guardrail-profiles"

// Handler answers the quota operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// GetTenantQuotas returns the workspace's effective limits and usage.
func (h *Handler) GetTenantQuotas(ctx context.Context, _ gen.GetTenantQuotasParams) (gen.GetTenantQuotasRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetTenantQuotasRes](ctx, h.errs, err), nil
	}
	view, err := h.svc.Quotas(ctx, t.ID, t.Slug)
	if err != nil {
		return api.Fail[gen.GetTenantQuotasRes](ctx, h.errs, err), nil
	}
	return &gen.TenantQuotaHeaders{XTraceID: api.TraceID(ctx), Response: toQuotaAPI(view)}, nil
}

// ListTenantGuardrailProfiles returns one page of profiles in reference order.
func (h *Handler) ListTenantGuardrailProfiles(ctx context.Context, params gen.ListTenantGuardrailProfilesParams) (gen.ListTenantGuardrailProfilesRes, error) {
	page, err := api.ParsePage(params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""), profilePageKey, 1, false)
	if err != nil {
		return api.Fail[gen.ListTenantGuardrailProfilesRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListProfiles(ctx, page)
	if err != nil {
		return api.Fail[gen.ListTenantGuardrailProfilesRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(row db.ListLimitProfilesRow) []string {
		return []string{row.ProfileRef}
	})
	if err != nil {
		return api.Fail[gen.ListTenantGuardrailProfilesRes](ctx, h.errs, err), nil
	}
	out := make([]gen.TenantGuardrailProfile, len(rows))
	for i, row := range rows {
		out[i] = toListedProfileAPI(row)
	}
	res := &gen.ListTenantGuardrailProfilesOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// CreateTenantGuardrailProfile creates a limit profile.
func (h *Handler) CreateTenantGuardrailProfile(ctx context.Context, req *gen.TenantGuardrailProfileRequest) (gen.CreateTenantGuardrailProfileRes, error) {
	var patch *limitPatch
	if values, ok := req.Limits.Get(); ok {
		parsed, err := limitsFromAPI(values)
		if err != nil {
			return api.Fail[gen.CreateTenantGuardrailProfileRes](ctx, h.errs, err), nil
		}
		patch = &parsed
	}
	row, err := h.svc.CreateProfile(ctx, profileInput{
		ProfileRef: req.ProfileRef, DisplayName: req.DisplayName,
		Description: optionalString(req.Description), IsActive: req.IsActive.Or(true),
		IsDefault: req.IsDefault.Or(false), Limits: patch,
	})
	if err != nil {
		return api.Fail[gen.CreateTenantGuardrailProfileRes](ctx, h.errs, err), nil
	}
	return &gen.TenantGuardrailProfileHeaders{XTraceID: api.TraceID(ctx), Response: toProfileAPI(row)}, nil
}

// GetTenantGuardrailProfile returns a limit profile.
func (h *Handler) GetTenantGuardrailProfile(ctx context.Context, params gen.GetTenantGuardrailProfileParams) (gen.GetTenantGuardrailProfileRes, error) {
	row, err := h.svc.GetProfile(ctx, params.ProfileRef)
	if err != nil {
		return api.Fail[gen.GetTenantGuardrailProfileRes](ctx, h.errs, err), nil
	}
	return &gen.TenantGuardrailProfileHeaders{XTraceID: api.TraceID(ctx), Response: toProfileAPI(row)}, nil
}

// UpdateTenantGuardrailProfile replaces a limit profile's writable state.
func (h *Handler) UpdateTenantGuardrailProfile(ctx context.Context, req *gen.UpdateTenantGuardrailProfileRequest, params gen.UpdateTenantGuardrailProfileParams) (gen.UpdateTenantGuardrailProfileRes, error) {
	patch, err := limitsFromAPI(req.Limits)
	if err != nil {
		return api.Fail[gen.UpdateTenantGuardrailProfileRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.UpdateProfile(ctx, params.ProfileRef, profileUpdate{
		DisplayName: req.DisplayName, Description: nilString(req.Description),
		IsActive: req.IsActive, IsDefault: req.IsDefault, Limits: patch,
	})
	if err != nil {
		return api.Fail[gen.UpdateTenantGuardrailProfileRes](ctx, h.errs, err), nil
	}
	return &gen.TenantGuardrailProfileHeaders{XTraceID: api.TraceID(ctx), Response: toProfileAPI(row)}, nil
}

// DeleteTenantGuardrailProfile deletes a limit profile.
func (h *Handler) DeleteTenantGuardrailProfile(ctx context.Context, params gen.DeleteTenantGuardrailProfileParams) (gen.DeleteTenantGuardrailProfileRes, error) {
	if err := h.svc.DeleteProfile(ctx, params.ProfileRef); err != nil {
		return api.Fail[gen.DeleteTenantGuardrailProfileRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteTenantGuardrailProfileNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// AssignTenantGuardrailProfile assigns a limit profile to a workspace.
func (h *Handler) AssignTenantGuardrailProfile(ctx context.Context, req *gen.AssignTenantGuardrailProfileRequest, params gen.AssignTenantGuardrailProfileParams) (gen.AssignTenantGuardrailProfileRes, error) {
	view, err := h.svc.AssignProfile(ctx, string(params.Slug), req.ProfileRef)
	if err != nil {
		return api.Fail[gen.AssignTenantGuardrailProfileRes](ctx, h.errs, err), nil
	}
	return &gen.TenantQuotaHeaders{XTraceID: api.TraceID(ctx), Response: toQuotaAPI(view)}, nil
}

// GetTenantGuardrailOverrides returns a workspace's overrides.
func (h *Handler) GetTenantGuardrailOverrides(ctx context.Context, params gen.GetTenantGuardrailOverridesParams) (gen.GetTenantGuardrailOverridesRes, error) {
	overrides, err := h.svc.Overrides(ctx, string(params.Slug))
	if err != nil {
		return api.Fail[gen.GetTenantGuardrailOverridesRes](ctx, h.errs, err), nil
	}
	return &gen.TenantGuardrailOverridesHeaders{XTraceID: api.TraceID(ctx), Response: toOverridesAPI(overrides)}, nil
}

// PutTenantGuardrailOverrides replaces a workspace's overrides.
func (h *Handler) PutTenantGuardrailOverrides(ctx context.Context, req *gen.QuotaValues, params gen.PutTenantGuardrailOverridesParams) (gen.PutTenantGuardrailOverridesRes, error) {
	patch, spamScan, err := overridesFromAPI(*req)
	if err != nil {
		return api.Fail[gen.PutTenantGuardrailOverridesRes](ctx, h.errs, err), nil
	}
	overrides, err := h.svc.PutOverrides(ctx, string(params.Slug), OverridesUpdate{
		Limits: patch, SpamScan: spamScan, UpdatedBy: updatedBy(ctx),
	})
	if err != nil {
		return api.Fail[gen.PutTenantGuardrailOverridesRes](ctx, h.errs, err), nil
	}
	return &gen.TenantGuardrailOverridesHeaders{XTraceID: api.TraceID(ctx), Response: toOverridesAPI(overrides)}, nil
}

// DeleteTenantGuardrailOverrides removes a workspace's overrides.
func (h *Handler) DeleteTenantGuardrailOverrides(ctx context.Context, params gen.DeleteTenantGuardrailOverridesParams) (gen.DeleteTenantGuardrailOverridesRes, error) {
	if err := h.svc.DeleteOverrides(ctx, string(params.Slug)); err != nil {
		return api.Fail[gen.DeleteTenantGuardrailOverridesRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteTenantGuardrailOverridesNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// updatedBy names the caller in a feature row's updated_by, as kind:id.
func updatedBy(ctx context.Context) string {
	principal, ok := identity.FromContext(ctx)
	if !ok {
		return identity.AuditSystem
	}
	id, kind := identity.AuditActor(principal)
	return kind + ":" + id
}

// optionalString reads an optional nullable body string.
func optionalString(value gen.OptNilString) *string {
	v, ok := value.Get()
	if !ok {
		return nil
	}
	return &v
}

// nilString reads a required nullable body string.
func nilString(value gen.NilString) *string {
	v, ok := value.Get()
	if !ok {
		return nil
	}
	return &v
}
