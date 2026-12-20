// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package connectedapp

import (
	"context"
	"errors"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
)

// errNoPrincipal is an operation that reached its handler without the security handler.
var errNoPrincipal = errors.New("connectedapp: the operation's principal was not resolved")

// Handler answers the connected-app operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// GetConnectedAppVerification returns the consent screen for a typed user code.
func (h *Handler) GetConnectedAppVerification(ctx context.Context, params gen.GetConnectedAppVerificationParams) (gen.GetConnectedAppVerificationRes, error) {
	principal, ok := identity.FromContext(ctx)
	if !ok || principal.Kind != identity.Human {
		return api.Fail[gen.GetConnectedAppVerificationRes](ctx, h.errs, errNoPrincipal), nil
	}
	verification, err := h.svc.Verification(ctx, principal.UserID, params.UserCode)
	if err != nil {
		return api.Fail[gen.GetConnectedAppVerificationRes](ctx, h.errs, err), nil
	}
	scopes := make([]gen.ConnectedAppScope, len(verification.Scopes))
	for i, scope := range verification.Scopes {
		scopes[i] = gen.ConnectedAppScope{Scope: scope.Scope, Description: scope.Description}
	}
	workspaces := make([]gen.Membership, len(verification.Workspaces))
	for i, workspace := range verification.Workspaces {
		workspaces[i] = gen.Membership{TenantID: workspace.ID, Slug: gen.TenantSlug(workspace.Slug), Role: gen.MemberRole(workspace.Role)}
	}
	return &gen.ConnectedAppVerificationHeaders{
		XTraceID: api.TraceID(ctx),
		Response: gen.ConnectedAppVerification{
			AppName:    verification.AppName,
			UserCode:   verification.UserCode,
			Scopes:     scopes,
			Workspaces: workspaces,
		},
	}, nil
}

// DecideConnectedAppVerification records the member's approval or denial.
func (h *Handler) DecideConnectedAppVerification(ctx context.Context, req *gen.ConnectedAppDecisionRequest) (gen.DecideConnectedAppVerificationRes, error) {
	principal, ok := identity.FromContext(ctx)
	if !ok || principal.Kind != identity.Human {
		return api.Fail[gen.DecideConnectedAppVerificationRes](ctx, h.errs, errNoPrincipal), nil
	}
	err := h.svc.Decide(ctx, principal, Decide{
		UserCode:   req.UserCode,
		TenantSlug: string(req.TenantSlug),
		Scopes:     req.Scopes,
		Approve:    req.Decision == gen.ConnectedAppDecisionRequestDecisionApprove,
	})
	if err != nil {
		return api.Fail[gen.DecideConnectedAppVerificationRes](ctx, h.errs, err), nil
	}
	return &gen.DecideConnectedAppVerificationNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// ListConnectedApps lists the workspace's installations.
func (h *Handler) ListConnectedApps(ctx context.Context, _ gen.ListConnectedAppsParams) (gen.ListConnectedAppsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListConnectedAppsRes](ctx, h.errs, err), nil
	}
	installations, err := h.svc.Installations(ctx, t)
	if err != nil {
		return api.Fail[gen.ListConnectedAppsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.ConnectedAppInstallation, len(installations))
	for i, installation := range installations {
		out[i] = toAPI(installation)
	}
	return &gen.ListConnectedAppsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// RevokeConnectedApp ends an installation and every token it holds.
func (h *Handler) RevokeConnectedApp(ctx context.Context, params gen.RevokeConnectedAppParams) (gen.RevokeConnectedAppRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.RevokeConnectedAppRes](ctx, h.errs, err), nil
	}
	actor, ok := identity.FromContext(ctx)
	if !ok {
		return api.Fail[gen.RevokeConnectedAppRes](ctx, h.errs, errNoPrincipal), nil
	}
	if err := h.svc.RevokeInstallation(ctx, t, actor, params.InstallationID); err != nil {
		return api.Fail[gen.RevokeConnectedAppRes](ctx, h.errs, err), nil
	}
	return &gen.RevokeConnectedAppNoContent{XTraceID: api.TraceID(ctx)}, nil
}

func toAPI(installation Installation) gen.ConnectedAppInstallation {
	out := gen.ConnectedAppInstallation{
		ID:         installation.ID,
		AppName:    installation.AppName,
		ClientID:   installation.ClientID,
		Scopes:     installation.Scopes,
		Status:     gen.ConnectedAppInstallationStatus(installation.Status),
		ApprovedAt: installation.ApprovedAt.UTC(),
	}
	if installation.RevokedAt != nil {
		out.RevokedAt = gen.NewOptDateTime(installation.RevokedAt.UTC())
	}
	if installation.LastUsedAt != nil {
		out.LastUsedAt = gen.NewOptDateTime(installation.LastUsedAt.UTC())
	}
	return out
}
