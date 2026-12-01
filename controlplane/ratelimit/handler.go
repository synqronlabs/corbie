package ratelimit

import (
	"context"
	"uuid"

	googleuuid "github.com/google/uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
)

// Handler answers the MTA rate-limit override and control-plane operation rate-limit operations.
// The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler { return &Handler{svc: svc, errs: errs} }

// GetGlobalMTARateLimitOverride returns the global override, or the default policy when none is
// stored.
func (h *Handler) GetGlobalMTARateLimitOverride(ctx context.Context) (gen.GetGlobalMTARateLimitOverrideRes, error) {
	view, err := h.svc.GlobalOverride(ctx)
	if err != nil {
		return api.Fail[gen.GetGlobalMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	return &gen.MTARateLimitOverrideHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(view)}, nil
}

// PutGlobalMTARateLimitOverride replaces the global override.
func (h *Handler) PutGlobalMTARateLimitOverride(ctx context.Context, req *gen.MTARateLimitPolicy) (gen.PutGlobalMTARateLimitOverrideRes, error) {
	view, err := h.svc.SetGlobalOverride(ctx, mtaPolicy(req))
	if err != nil {
		return api.Fail[gen.PutGlobalMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	return &gen.MTARateLimitOverrideHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(view)}, nil
}

// DeleteGlobalMTARateLimitOverride removes the global override.
func (h *Handler) DeleteGlobalMTARateLimitOverride(ctx context.Context) (gen.DeleteGlobalMTARateLimitOverrideRes, error) {
	if err := h.svc.DeleteGlobalOverride(ctx); err != nil {
		return api.Fail[gen.DeleteGlobalMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteGlobalMTARateLimitOverrideNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// GetTenantMTARateLimitOverride returns the workspace's override and what it inherits.
func (h *Handler) GetTenantMTARateLimitOverride(ctx context.Context, _ gen.GetTenantMTARateLimitOverrideParams) (gen.GetTenantMTARateLimitOverrideRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetTenantMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	view, err := h.svc.TenantOverride(ctx, t)
	if err != nil {
		return api.Fail[gen.GetTenantMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	return &gen.MTARateLimitOverrideHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(view)}, nil
}

// PutTenantMTARateLimitOverride replaces the workspace's override.
func (h *Handler) PutTenantMTARateLimitOverride(ctx context.Context, req *gen.MTARateLimitPolicy, _ gen.PutTenantMTARateLimitOverrideParams) (gen.PutTenantMTARateLimitOverrideRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.PutTenantMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	view, err := h.svc.SetTenantOverride(ctx, t, mtaPolicy(req))
	if err != nil {
		return api.Fail[gen.PutTenantMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	return &gen.MTARateLimitOverrideHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(view)}, nil
}

// DeleteTenantMTARateLimitOverride removes the workspace's override.
func (h *Handler) DeleteTenantMTARateLimitOverride(ctx context.Context, _ gen.DeleteTenantMTARateLimitOverrideParams) (gen.DeleteTenantMTARateLimitOverrideRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteTenantMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	if err := h.svc.DeleteTenantOverride(ctx, t); err != nil {
		return api.Fail[gen.DeleteTenantMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteTenantMTARateLimitOverrideNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// GetListenerMTARateLimitOverride returns the listener's override and what it inherits.
func (h *Handler) GetListenerMTARateLimitOverride(ctx context.Context, params gen.GetListenerMTARateLimitOverrideParams) (gen.GetListenerMTARateLimitOverrideRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetListenerMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	view, err := h.svc.ListenerOverride(ctx, t, googleuuid.UUID(params.ListenerID))
	if err != nil {
		return api.Fail[gen.GetListenerMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	return &gen.MTARateLimitOverrideHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(view)}, nil
}

// PutListenerMTARateLimitOverride replaces the listener's override.
func (h *Handler) PutListenerMTARateLimitOverride(ctx context.Context, req *gen.MTARateLimitPolicy, params gen.PutListenerMTARateLimitOverrideParams) (gen.PutListenerMTARateLimitOverrideRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.PutListenerMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	view, err := h.svc.SetListenerOverride(ctx, t, googleuuid.UUID(params.ListenerID), mtaPolicy(req))
	if err != nil {
		return api.Fail[gen.PutListenerMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	return &gen.MTARateLimitOverrideHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(view)}, nil
}

// DeleteListenerMTARateLimitOverride removes the listener's override.
func (h *Handler) DeleteListenerMTARateLimitOverride(ctx context.Context, params gen.DeleteListenerMTARateLimitOverrideParams) (gen.DeleteListenerMTARateLimitOverrideRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteListenerMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	if err := h.svc.DeleteListenerOverride(ctx, t, googleuuid.UUID(params.ListenerID)); err != nil {
		return api.Fail[gen.DeleteListenerMTARateLimitOverrideRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteListenerMTARateLimitOverrideNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// ListControlPlaneOperationRateLimits returns every operation with a default rate limit.
func (h *Handler) ListControlPlaneOperationRateLimits(ctx context.Context) (gen.ListControlPlaneOperationRateLimitsRes, error) {
	operations, err := h.svc.ListOperations(ctx)
	if err != nil {
		return api.Fail[gen.ListControlPlaneOperationRateLimitsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.ControlPlaneOperationRateLimit, len(operations))
	for i, operation := range operations {
		out[i] = toAPIOperation(operation)
	}
	return &gen.ListControlPlaneOperationRateLimitsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// GetControlPlaneOperationRateLimit returns one operation's default rate limit.
func (h *Handler) GetControlPlaneOperationRateLimit(ctx context.Context, params gen.GetControlPlaneOperationRateLimitParams) (gen.GetControlPlaneOperationRateLimitRes, error) {
	operation, err := h.svc.Operation(ctx, params.OperationID)
	if err != nil {
		return api.Fail[gen.GetControlPlaneOperationRateLimitRes](ctx, h.errs, err), nil
	}
	return &gen.ControlPlaneOperationRateLimitHeaders{XTraceID: api.TraceID(ctx), Response: toAPIOperation(operation)}, nil
}

// PutControlPlaneOperationRateLimit replaces one operation's default rate limit.
func (h *Handler) PutControlPlaneOperationRateLimit(ctx context.Context, req *gen.ControlPlaneRateLimitPolicy, params gen.PutControlPlaneOperationRateLimitParams) (gen.PutControlPlaneOperationRateLimitRes, error) {
	operation, err := h.svc.SetOperation(ctx, params.OperationID, requestPolicy(req))
	if err != nil {
		return api.Fail[gen.PutControlPlaneOperationRateLimitRes](ctx, h.errs, err), nil
	}
	return &gen.ControlPlaneOperationRateLimitHeaders{XTraceID: api.TraceID(ctx), Response: toAPIOperation(operation)}, nil
}

// DeleteControlPlaneOperationRateLimit removes one operation's default rate limit.
func (h *Handler) DeleteControlPlaneOperationRateLimit(ctx context.Context, params gen.DeleteControlPlaneOperationRateLimitParams) (gen.DeleteControlPlaneOperationRateLimitRes, error) {
	if err := h.svc.DeleteOperation(ctx, params.OperationID); err != nil {
		return api.Fail[gen.DeleteControlPlaneOperationRateLimitRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteControlPlaneOperationRateLimitNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// GetTenantControlPlaneOperationRateLimit returns a workspace's effective rate limit.
func (h *Handler) GetTenantControlPlaneOperationRateLimit(ctx context.Context, params gen.GetTenantControlPlaneOperationRateLimitParams) (gen.GetTenantControlPlaneOperationRateLimitRes, error) {
	view, err := h.svc.TenantOperation(ctx, string(params.Slug), params.OperationID)
	if err != nil {
		return api.Fail[gen.GetTenantControlPlaneOperationRateLimitRes](ctx, h.errs, err), nil
	}
	return &gen.TenantControlPlaneOperationRateLimitHeaders{XTraceID: api.TraceID(ctx), Response: toAPITenantOperation(view)}, nil
}

// PutTenantControlPlaneOperationRateLimit replaces a workspace's operation override.
func (h *Handler) PutTenantControlPlaneOperationRateLimit(ctx context.Context, req *gen.ControlPlaneRateLimitPolicy, params gen.PutTenantControlPlaneOperationRateLimitParams) (gen.PutTenantControlPlaneOperationRateLimitRes, error) {
	view, err := h.svc.SetTenantOperation(ctx, string(params.Slug), params.OperationID, requestPolicy(req))
	if err != nil {
		return api.Fail[gen.PutTenantControlPlaneOperationRateLimitRes](ctx, h.errs, err), nil
	}
	return &gen.TenantControlPlaneOperationRateLimitHeaders{XTraceID: api.TraceID(ctx), Response: toAPITenantOperation(view)}, nil
}

// DeleteTenantControlPlaneOperationRateLimit removes a workspace's operation override.
func (h *Handler) DeleteTenantControlPlaneOperationRateLimit(ctx context.Context, params gen.DeleteTenantControlPlaneOperationRateLimitParams) (gen.DeleteTenantControlPlaneOperationRateLimitRes, error) {
	if err := h.svc.DeleteTenantOperation(ctx, string(params.Slug), params.OperationID); err != nil {
		return api.Fail[gen.DeleteTenantControlPlaneOperationRateLimitRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteTenantControlPlaneOperationRateLimitNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// mtaPolicy turns the contract's MTA policy into the service's.
func mtaPolicy(req *gen.MTARateLimitPolicy) Policy {
	return Policy{
		MessageRatePerMinute:   req.MessageRatePerMinute,
		RecipientRatePerMinute: req.RecipientRatePerMinute,
		TaskRatePerMinute:      req.TaskRatePerMinute,
		Burst:                  req.Burst,
		MaxConcurrency:         req.MaxConcurrency,
	}
}

// requestPolicy turns the contract's control-plane policy into the service's.
func requestPolicy(req *gen.ControlPlaneRateLimitPolicy) RequestPolicy {
	return RequestPolicy{RequestsPerMinute: req.RequestsPerMinute, Burst: req.Burst}
}

// toAPI is an MTA override as the API shows it.
func toAPI(view Override) gen.MTARateLimitOverride {
	out := gen.MTARateLimitOverride{
		Scope: gen.MTARateLimitOverrideScope(view.Scope), Inherited: toAPIPolicy(view.Inherited),
		Effective: toAPIPolicy(view.Effective), EffectiveSource: gen.MTARateLimitOverrideEffectiveSource(view.Source),
	}
	if view.TenantID != googleuuid.Nil {
		out.TenantID = gen.NewOptUUID(uuid.UUID(view.TenantID))
	}
	if view.ListenerID != googleuuid.Nil {
		out.ListenerID = gen.NewOptUUID(uuid.UUID(view.ListenerID))
	}
	if view.Override == nil {
		out.Override.SetToNull()
	} else {
		out.Override.SetTo(toAPIPolicy(*view.Override))
	}
	return out
}

// toAPIPolicy is an MTA policy as the API shows it.
func toAPIPolicy(policy Policy) gen.MTARateLimitPolicy {
	return gen.MTARateLimitPolicy{
		MessageRatePerMinute: policy.MessageRatePerMinute, RecipientRatePerMinute: policy.RecipientRatePerMinute,
		TaskRatePerMinute: policy.TaskRatePerMinute, Burst: policy.Burst, MaxConcurrency: policy.MaxConcurrency,
	}
}

// toAPIRequestPolicy is a control-plane policy as the API shows it.
func toAPIRequestPolicy(policy RequestPolicy) gen.ControlPlaneRateLimitPolicy {
	return gen.ControlPlaneRateLimitPolicy{RequestsPerMinute: policy.RequestsPerMinute, Burst: policy.Burst}
}

// toAPIOperation is an operation default as the API shows it.
func toAPIOperation(operation Operation) gen.ControlPlaneOperationRateLimit {
	return gen.ControlPlaneOperationRateLimit{
		OperationID: operation.OperationID, Policy: toAPIRequestPolicy(operation.Policy),
	}
}

// toAPITenantOperation is a workspace's effective operation rate limit as the API shows it.
func toAPITenantOperation(view TenantOperation) gen.TenantControlPlaneOperationRateLimit {
	out := gen.TenantControlPlaneOperationRateLimit{
		TenantID: uuid.UUID(view.TenantID), TenantSlug: view.TenantSlug, OperationID: view.OperationID,
		Inherited: toAPIRequestPolicy(view.Inherited), Effective: toAPIRequestPolicy(view.Effective),
		EffectiveSource: gen.TenantControlPlaneOperationRateLimitEffectiveSource(view.Source),
	}
	if view.Override == nil {
		out.Override.SetToNull()
	} else {
		out.Override.SetTo(toAPIRequestPolicy(*view.Override))
	}
	return out
}
