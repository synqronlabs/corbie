// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ippool

import (
	"context"
	"time"

	"uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	db "corbie.sh/store/postgres/gen"
)

// Page token keys. Each list's tokens are bound to the list and its filters.
const (
	poolPageKey  = "platform-ip-pools"
	leasePageKey = "platform-dedicated-ip-leases"
	agentPageKey = "platform-edge-agents"
)

// Handler answers the platform's IP pool, address, dedicated lease, and edge-agent operations. The
// composed server embeds it.
type Handler struct {
	svc    *Service
	agents *AgentService
	errs   *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, agents *AgentService, errs *api.Errors) *Handler {
	return &Handler{svc: svc, agents: agents, errs: errs}
}

// ListEdgeAgents returns one page of agents in name order.
func (h *Handler) ListEdgeAgents(ctx context.Context, params gen.ListEdgeAgentsParams) (gen.ListEdgeAgentsRes, error) {
	page, err := api.ParsePage(params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""), agentPageKey, 2, false)
	if err != nil {
		return api.Fail[gen.ListEdgeAgentsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListAgents(ctx, page)
	if err != nil {
		return api.Fail[gen.ListEdgeAgentsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(agent db.EdgeAgent) []string {
		return []string{agent.Name, agent.ID.String()}
	})
	if err != nil {
		return api.Fail[gen.ListEdgeAgentsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.EdgeAgent, len(rows))
	for i, row := range rows {
		out[i] = toAPIAgent(row)
	}
	res := &gen.ListEdgeAgentsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// CreateEdgeAgent issues a single-use enrollment token.
func (h *Handler) CreateEdgeAgent(ctx context.Context, req *gen.CreateEdgeAgentRequest) (gen.CreateEdgeAgentRes, error) {
	enrollment, err := h.agents.IssueEnrollment(ctx, req.Name)
	if err != nil {
		return api.Fail[gen.CreateEdgeAgentRes](ctx, h.errs, err), nil
	}
	return &gen.EdgeAgentEnrollmentHeaders{
		Location: gen.NewOptString("/v1/platform/edge-agents/" + enrollment.AgentID.String()),
		XTraceID: api.TraceID(ctx),
		Response: gen.EdgeAgentEnrollment{
			Agent:               toAPIAgent(enrollment.Agent),
			EnrollmentToken:     enrollment.Token,
			EnrollmentExpiresAt: enrollment.ExpiresAt,
		},
	}, nil
}

// GetEdgeAgent returns an agent's stored state.
func (h *Handler) GetEdgeAgent(ctx context.Context, params gen.GetEdgeAgentParams) (gen.GetEdgeAgentRes, error) {
	agent, err := h.agents.Status(ctx, params.AgentID)
	if err != nil {
		return api.Fail[gen.GetEdgeAgentRes](ctx, h.errs, err), nil
	}
	return &gen.EdgeAgentHeaders{XTraceID: api.TraceID(ctx), Response: toAPIAgent(agent)}, nil
}

// RevokeEdgeAgent ends an agent's admission.
func (h *Handler) RevokeEdgeAgent(ctx context.Context, params gen.RevokeEdgeAgentParams) (gen.RevokeEdgeAgentRes, error) {
	if err := h.agents.Revoke(ctx, params.AgentID); err != nil {
		return api.Fail[gen.RevokeEdgeAgentRes](ctx, h.errs, err), nil
	}
	return &gen.RevokeEdgeAgentNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// EnrollEdgeAgent exchanges a single-use token for the agent's credential.
func (h *Handler) EnrollEdgeAgent(ctx context.Context, req *gen.EnrollEdgeAgentRequest) (gen.EnrollEdgeAgentRes, error) {
	credential, err := h.agents.Enroll(ctx, req.Token)
	if err != nil {
		return api.Fail[gen.EnrollEdgeAgentRes](ctx, h.errs, err), nil
	}
	return &gen.EdgeAgentCredentialHeaders{
		XTraceID: api.TraceID(ctx),
		Response: gen.EdgeAgentCredential{
			AgentID:  credential.AgentID,
			NkeySeed: credential.Seed,
		},
	}, nil
}

// RotateEdgeAgentCredential replaces an active agent's credential.
func (h *Handler) RotateEdgeAgentCredential(ctx context.Context, params gen.RotateEdgeAgentCredentialParams) (gen.RotateEdgeAgentCredentialRes, error) {
	credential, err := h.agents.Rotate(ctx, params.AgentID)
	if err != nil {
		return api.Fail[gen.RotateEdgeAgentCredentialRes](ctx, h.errs, err), nil
	}
	return &gen.EdgeAgentCredentialHeaders{
		XTraceID: api.TraceID(ctx),
		Response: gen.EdgeAgentCredential{
			AgentID:  credential.AgentID,
			NkeySeed: credential.Seed,
		},
	}, nil
}

// RemoveIPAddressFromPool clears a paused address's pool before its agent is revoked.
func (h *Handler) RemoveIPAddressFromPool(ctx context.Context, params gen.RemoveIPAddressFromPoolParams) (gen.RemoveIPAddressFromPoolRes, error) {
	if _, err := h.svc.RemoveAddressFromPool(ctx, params.PoolID, params.IPAddressID); err != nil {
		return api.Fail[gen.RemoveIPAddressFromPoolRes](ctx, h.errs, err), nil
	}
	return &gen.RemoveIPAddressFromPoolNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// ListIPPools returns one page of pools in name order.
func (h *Handler) ListIPPools(ctx context.Context, params gen.ListIPPoolsParams) (gen.ListIPPoolsRes, error) {
	page, err := api.ParsePage(params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""), poolPageKey, 2, false)
	if err != nil {
		return api.Fail[gen.ListIPPoolsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListPools(ctx, page)
	if err != nil {
		return api.Fail[gen.ListIPPoolsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(pool db.IpPool) []string {
		return []string{pool.Name, pool.ID.String()}
	})
	if err != nil {
		return api.Fail[gen.ListIPPoolsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.IPPool, len(rows))
	for i, row := range rows {
		if out[i], err = h.toAPIPool(ctx, row); err != nil {
			return api.Fail[gen.ListIPPoolsRes](ctx, h.errs, err), nil
		}
	}
	res := &gen.ListIPPoolsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// CreateIPPool adds a pool in provisioning.
func (h *Handler) CreateIPPool(ctx context.Context, req *gen.CreateIPPoolRequest) (gen.CreateIPPoolRes, error) {
	in := PoolInput{Name: req.Name, StreamType: string(req.StreamType), WarmupSteps: warmupStepsInput(req.WarmupSteps)}
	if weight, ok := req.Weight.Get(); ok {
		in.Weight = new(int32(weight))
	}
	pool, err := h.svc.CreatePool(ctx, in)
	if err != nil {
		return api.Fail[gen.CreateIPPoolRes](ctx, h.errs, err), nil
	}
	response, err := h.toAPIPool(ctx, pool)
	if err != nil {
		return api.Fail[gen.CreateIPPoolRes](ctx, h.errs, err), nil
	}
	return &gen.IPPoolHeaders{
		Location: gen.NewOptString("/v1/platform/ip-pools/" + pool.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: response,
	}, nil
}

// GetIPPool returns a pool.
func (h *Handler) GetIPPool(ctx context.Context, params gen.GetIPPoolParams) (gen.GetIPPoolRes, error) {
	pool, err := h.svc.GetPool(ctx, params.PoolID)
	if err != nil {
		return api.Fail[gen.GetIPPoolRes](ctx, h.errs, err), nil
	}
	response, err := h.toAPIPool(ctx, pool)
	if err != nil {
		return api.Fail[gen.GetIPPoolRes](ctx, h.errs, err), nil
	}
	return &gen.GetIPPoolOKHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// ReconcileIPPool moves a pool to the declared lifecycle state.
func (h *Handler) ReconcileIPPool(ctx context.Context, req *gen.ReconcileIPPoolRequest, params gen.ReconcileIPPoolParams) (gen.ReconcileIPPoolRes, error) {
	pool, err := h.svc.ReconcilePool(ctx, params.PoolID, PoolInput{
		Name: req.Name, StreamType: string(req.StreamType), Status: string(req.Status),
		Weight: new(int32(req.Weight)), WarmupSteps: warmupStepsInput(req.WarmupSteps),
	})
	if err != nil {
		return api.Fail[gen.ReconcileIPPoolRes](ctx, h.errs, err), nil
	}
	response, err := h.toAPIPool(ctx, pool)
	if err != nil {
		return api.Fail[gen.ReconcileIPPoolRes](ctx, h.errs, err), nil
	}
	return &gen.GetIPPoolOKHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// DeleteIPPool removes a drained pool.
func (h *Handler) DeleteIPPool(ctx context.Context, params gen.DeleteIPPoolParams) (gen.DeleteIPPoolRes, error) {
	if err := h.svc.DeletePool(ctx, params.PoolID); err != nil {
		return api.Fail[gen.DeleteIPPoolRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteIPPoolNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// ListIPAddresses returns one page of a pool's addresses.
func (h *Handler) ListIPAddresses(ctx context.Context, params gen.ListIPAddressesParams) (gen.ListIPAddressesRes, error) {
	poolID := params.PoolID
	page, err := api.ParsePage(params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""), poolID.String(), 1, false)
	if err != nil {
		return api.Fail[gen.ListIPAddressesRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListAddresses(ctx, poolID, page)
	if err != nil {
		return api.Fail[gen.ListIPAddressesRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(address db.IpAddress) []string { return []string{address.ID.String()} })
	if err != nil {
		return api.Fail[gen.ListIPAddressesRes](ctx, h.errs, err), nil
	}
	steps, err := h.poolSteps(ctx, poolID)
	if err != nil {
		return api.Fail[gen.ListIPAddressesRes](ctx, h.errs, err), nil
	}
	now := time.Now()
	out := make([]gen.IPAddress, len(rows))
	for i, row := range rows {
		out[i] = toAPIAddress(row, steps, now)
	}
	res := &gen.ListIPAddressesOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// CreateIPAddress places an address in a pool.
func (h *Handler) CreateIPAddress(ctx context.Context, req *gen.CreateIPAddressRequest, params gen.CreateIPAddressParams) (gen.CreateIPAddressRes, error) {
	address, err := h.svc.CreateAddress(ctx, params.PoolID, addressInput(req))
	if err != nil {
		return api.Fail[gen.CreateIPAddressRes](ctx, h.errs, err), nil
	}
	steps, err := h.poolSteps(ctx, params.PoolID)
	if err != nil {
		return api.Fail[gen.CreateIPAddressRes](ctx, h.errs, err), nil
	}
	return &gen.IPAddressHeaders{
		Location: gen.NewOptString("/v1/platform/ip-pools/" + params.PoolID.String() + "/ip-addresses/" + address.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: toAPIAddress(address, steps, time.Now()),
	}, nil
}

// GetIPAddress returns a pool's address.
func (h *Handler) GetIPAddress(ctx context.Context, params gen.GetIPAddressParams) (gen.GetIPAddressRes, error) {
	address, err := h.svc.GetAddress(ctx, params.PoolID, params.IPAddressID)
	if err != nil {
		return api.Fail[gen.GetIPAddressRes](ctx, h.errs, err), nil
	}
	steps, err := h.poolSteps(ctx, params.PoolID)
	if err != nil {
		return api.Fail[gen.GetIPAddressRes](ctx, h.errs, err), nil
	}
	return &gen.GetIPAddressOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPIAddress(address, steps, time.Now())}, nil
}

// DeleteIPAddress removes an address that is not sending.
func (h *Handler) DeleteIPAddress(ctx context.Context, params gen.DeleteIPAddressParams) (gen.DeleteIPAddressRes, error) {
	if err := h.svc.DeleteAddress(ctx, params.PoolID, params.IPAddressID); err != nil {
		return api.Fail[gen.DeleteIPAddressRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteIPAddressNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// UpdateIPAddressStatus activates or pauses an address.
func (h *Handler) UpdateIPAddressStatus(ctx context.Context, req *gen.UpdateIPAddressStatusRequest, params gen.UpdateIPAddressStatusParams) (gen.UpdateIPAddressStatusRes, error) {
	address, err := h.svc.SetAddressStatus(ctx, params.PoolID, params.IPAddressID, string(req.Status))
	if err != nil {
		return api.Fail[gen.UpdateIPAddressStatusRes](ctx, h.errs, err), nil
	}
	steps, err := h.poolSteps(ctx, params.PoolID)
	if err != nil {
		return api.Fail[gen.UpdateIPAddressStatusRes](ctx, h.errs, err), nil
	}
	return &gen.GetIPAddressOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPIAddress(address, steps, time.Now())}, nil
}

// ListDedicatedIPLeases returns one page of leases in workspace-slug order.
func (h *Handler) ListDedicatedIPLeases(ctx context.Context, params gen.ListDedicatedIPLeasesParams) (gen.ListDedicatedIPLeasesRes, error) {
	page, err := api.ParsePage(params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""), leasePageKey, 2, false)
	if err != nil {
		return api.Fail[gen.ListDedicatedIPLeasesRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListLeases(ctx, page)
	if err != nil {
		return api.Fail[gen.ListDedicatedIPLeasesRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(lease Lease) []string {
		return []string{lease.TenantSlug, lease.PoolID.String()}
	})
	if err != nil {
		return api.Fail[gen.ListDedicatedIPLeasesRes](ctx, h.errs, err), nil
	}
	out := make([]gen.DedicatedIPLease, len(rows))
	for i, row := range rows {
		out[i] = toAPILease(row)
	}
	res := &gen.ListDedicatedIPLeasesOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// CreateDedicatedIPLease gives a workspace a pool of its own.
func (h *Handler) CreateDedicatedIPLease(ctx context.Context, req *gen.CreateDedicatedIPLeaseRequest) (gen.CreateDedicatedIPLeaseRes, error) {
	lease, err := h.svc.CreateLease(ctx, LeaseInput{
		TenantSlug: string(req.TenantSlug), PoolID: req.PoolID, Ref: req.Ref.Or(""),
	})
	if err != nil {
		return api.Fail[gen.CreateDedicatedIPLeaseRes](ctx, h.errs, err), nil
	}
	return &gen.DedicatedIPLeaseHeaders{
		Location: gen.NewOptString("/v1/platform/dedicated-ip-leases/" + lease.TenantSlug + "/" + lease.PoolID.String()),
		XTraceID: api.TraceID(ctx),
		Response: toAPILease(lease),
	}, nil
}

// GetDedicatedIPLease returns a workspace's lease of a pool.
func (h *Handler) GetDedicatedIPLease(ctx context.Context, params gen.GetDedicatedIPLeaseParams) (gen.GetDedicatedIPLeaseRes, error) {
	lease, err := h.svc.GetLease(ctx, string(params.TenantSlug), params.PoolID)
	if err != nil {
		return api.Fail[gen.GetDedicatedIPLeaseRes](ctx, h.errs, err), nil
	}
	return &gen.GetDedicatedIPLeaseOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPILease(lease)}, nil
}

// DeleteDedicatedIPLease ends a lease once its pool is draining.
func (h *Handler) DeleteDedicatedIPLease(ctx context.Context, params gen.DeleteDedicatedIPLeaseParams) (gen.DeleteDedicatedIPLeaseRes, error) {
	if err := h.svc.DeleteLease(ctx, string(params.TenantSlug), params.PoolID); err != nil {
		return api.Fail[gen.DeleteDedicatedIPLeaseRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteDedicatedIPLeaseNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// addressInput is a create request as the service takes it.
func addressInput(req *gen.CreateIPAddressRequest) AddressInput {
	in := AddressInput{Address: req.IPAddress}
	if value, ok := req.WarmupStartedAt.Get(); ok {
		in.WarmupStartedAt = &value
	}
	return in
}

// warmupStepsInput is a request's steps as the service takes them; absent or null is none.
func warmupStepsInput(value gen.OptNilWarmupSteps) []WarmupStep {
	if !value.Set || value.Null {
		return nil
	}
	steps := make([]WarmupStep, len(value.Value))
	for i, step := range value.Value {
		steps[i] = WarmupStep{Day: step.Day, DailyCap: step.DailyCap}
	}
	return steps
}

// poolSteps reads the warmup steps of the pool an address operation names.
func (h *Handler) poolSteps(ctx context.Context, poolID uuid.UUID) ([]WarmupStep, error) {
	pool, err := h.svc.GetPool(ctx, poolID)
	if err != nil {
		return nil, err
	}
	return decodeWarmupSteps(pool.WarmupSteps)
}

// toAPIPool is a pool as the API shows it.
func (h *Handler) toAPIPool(ctx context.Context, pool db.IpPool) (gen.IPPool, error) {
	dedicated, err := h.svc.Dedicated(ctx, pool.ID)
	if err != nil {
		return gen.IPPool{}, err
	}
	steps, err := decodeWarmupSteps(pool.WarmupSteps)
	if err != nil {
		return gen.IPPool{}, err
	}
	out := gen.IPPool{
		ID:         pool.ID,
		Name:       pool.Name,
		StreamType: gen.IPPoolStreamType(pool.StreamType),
		Status:     gen.IPPoolStatus(pool.Status),
		Weight:     gen.IPPoolWeight(pool.Weight),
		Dedicated:  dedicated,
	}
	for _, step := range steps {
		out.WarmupSteps = append(out.WarmupSteps, gen.WarmupStep{Day: step.Day, DailyCap: step.DailyCap})
	}
	return out, nil
}

// toAPIAddress is an address as the API shows it, with its cap on the day of now.
func toAPIAddress(address db.IpAddress, steps []WarmupStep, now time.Time) gen.IPAddress {
	out := gen.IPAddress{
		ID:        address.ID,
		IPAddress: address.IpAddress.String(),
		Status:    gen.IPAddressStatus(address.Status),
	}
	if address.PoolID != nil {
		out.PoolID = *address.PoolID
	}
	if address.WarmupStartedAt.Valid {
		out.WarmupStartedAt.SetTo(address.WarmupStartedAt.Time.UTC())
	} else {
		out.WarmupStartedAt.SetToNull()
	}
	if dailyCap, capped := warmupDailyCap(steps, address.WarmupStartedAt, now); capped {
		out.WarmupDailyCap.SetTo(dailyCap)
	} else {
		out.WarmupDailyCap.SetToNull()
	}
	return out
}

// toAPIAgent is an edge agent as the API shows it. The credential and enrollment token are never
// part of this view: both are shown once, by the operation that mints them.
func toAPIAgent(agent db.EdgeAgent) gen.EdgeAgent {
	out := gen.EdgeAgent{
		ID:               agent.ID,
		Name:             agent.Name,
		Status:           gen.EdgeAgentStatus(agent.Status),
		ConfigGeneration: agent.ConfigGeneration,
		CreatedAt:        agent.CreatedAt.UTC(),
	}
	if agent.Version != nil {
		out.Version.SetTo(*agent.Version)
	} else {
		out.Version.SetToNull()
	}
	if agent.LastSeenAt.Valid {
		out.LastSeenAt.SetTo(agent.LastSeenAt.Time.UTC())
	} else {
		out.LastSeenAt.SetToNull()
	}
	return out
}

// toAPILease is a dedicated lease as the API shows it.
func toAPILease(lease Lease) gen.DedicatedIPLease {
	return gen.DedicatedIPLease{
		TenantID:   lease.TenantID,
		TenantSlug: gen.TenantSlug(lease.TenantSlug),
		PoolID:     lease.PoolID,
		Ref:        lease.Ref,
	}
}
