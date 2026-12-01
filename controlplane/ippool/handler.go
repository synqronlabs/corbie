package ippool

import (
	"context"
	stduuid "uuid"

	"github.com/google/uuid"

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
	agent, err := h.agents.Status(ctx, uuid.UUID(params.AgentID))
	if err != nil {
		return api.Fail[gen.GetEdgeAgentRes](ctx, h.errs, err), nil
	}
	return &gen.EdgeAgentHeaders{XTraceID: api.TraceID(ctx), Response: toAPIAgent(agent)}, nil
}

// RevokeEdgeAgent ends an agent's admission.
func (h *Handler) RevokeEdgeAgent(ctx context.Context, params gen.RevokeEdgeAgentParams) (gen.RevokeEdgeAgentRes, error) {
	if err := h.agents.Revoke(ctx, uuid.UUID(params.AgentID)); err != nil {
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
			AgentID:  stduuid.UUID(credential.AgentID),
			NkeySeed: credential.Seed,
		},
	}, nil
}

// RotateEdgeAgentCredential replaces an active agent's credential.
func (h *Handler) RotateEdgeAgentCredential(ctx context.Context, params gen.RotateEdgeAgentCredentialParams) (gen.RotateEdgeAgentCredentialRes, error) {
	credential, err := h.agents.Rotate(ctx, uuid.UUID(params.AgentID))
	if err != nil {
		return api.Fail[gen.RotateEdgeAgentCredentialRes](ctx, h.errs, err), nil
	}
	return &gen.EdgeAgentCredentialHeaders{
		XTraceID: api.TraceID(ctx),
		Response: gen.EdgeAgentCredential{
			AgentID:  stduuid.UUID(credential.AgentID),
			NkeySeed: credential.Seed,
		},
	}, nil
}

// RemoveIPAddressFromPool clears a paused address's pool before its agent is revoked.
func (h *Handler) RemoveIPAddressFromPool(ctx context.Context, params gen.RemoveIPAddressFromPoolParams) (gen.RemoveIPAddressFromPoolRes, error) {
	if _, err := h.svc.RemoveAddressFromPool(ctx, uuid.UUID(params.PoolID), uuid.UUID(params.IPAddressID)); err != nil {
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
	pool, err := h.svc.CreatePool(ctx, PoolInput{
		Name: req.Name, PoolType: string(req.PoolType), StreamType: string(req.StreamType),
	})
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
	pool, err := h.svc.GetPool(ctx, uuid.UUID(params.PoolID))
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
	pool, err := h.svc.ReconcilePool(ctx, uuid.UUID(params.PoolID), PoolInput{
		Name: req.Name, PoolType: string(req.PoolType), StreamType: string(req.StreamType), Status: string(req.Status),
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
	if err := h.svc.DeletePool(ctx, uuid.UUID(params.PoolID)); err != nil {
		return api.Fail[gen.DeleteIPPoolRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteIPPoolNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// ListIPAddresses returns one page of a pool's addresses.
func (h *Handler) ListIPAddresses(ctx context.Context, params gen.ListIPAddressesParams) (gen.ListIPAddressesRes, error) {
	poolID := uuid.UUID(params.PoolID)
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
	out := make([]gen.IPAddress, len(rows))
	for i, row := range rows {
		out[i] = toAPIAddress(row)
	}
	res := &gen.ListIPAddressesOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// CreateIPAddress places an address in a pool.
func (h *Handler) CreateIPAddress(ctx context.Context, req *gen.CreateIPAddressRequest, params gen.CreateIPAddressParams) (gen.CreateIPAddressRes, error) {
	address, err := h.svc.CreateAddress(ctx, uuid.UUID(params.PoolID), addressInput(req))
	if err != nil {
		return api.Fail[gen.CreateIPAddressRes](ctx, h.errs, err), nil
	}
	return &gen.IPAddressHeaders{
		Location: gen.NewOptString("/v1/platform/ip-pools/" + params.PoolID.String() + "/ip-addresses/" + address.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: toAPIAddress(address),
	}, nil
}

// GetIPAddress returns a pool's address.
func (h *Handler) GetIPAddress(ctx context.Context, params gen.GetIPAddressParams) (gen.GetIPAddressRes, error) {
	address, err := h.svc.GetAddress(ctx, uuid.UUID(params.PoolID), uuid.UUID(params.IPAddressID))
	if err != nil {
		return api.Fail[gen.GetIPAddressRes](ctx, h.errs, err), nil
	}
	return &gen.GetIPAddressOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPIAddress(address)}, nil
}

// DeleteIPAddress removes an address that is not sending.
func (h *Handler) DeleteIPAddress(ctx context.Context, params gen.DeleteIPAddressParams) (gen.DeleteIPAddressRes, error) {
	if err := h.svc.DeleteAddress(ctx, uuid.UUID(params.PoolID), uuid.UUID(params.IPAddressID)); err != nil {
		return api.Fail[gen.DeleteIPAddressRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteIPAddressNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// UpdateIPAddressStatus activates or pauses an address.
func (h *Handler) UpdateIPAddressStatus(ctx context.Context, req *gen.UpdateIPAddressStatusRequest, params gen.UpdateIPAddressStatusParams) (gen.UpdateIPAddressStatusRes, error) {
	address, err := h.svc.SetAddressStatus(ctx, uuid.UUID(params.PoolID), uuid.UUID(params.IPAddressID), string(req.Status))
	if err != nil {
		return api.Fail[gen.UpdateIPAddressStatusRes](ctx, h.errs, err), nil
	}
	return &gen.GetIPAddressOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPIAddress(address)}, nil
}

// UpdateIPAddressReputationScore answers the contract's removed reputation-score operation: an IP's
// reputation is measured from delivery outcomes, so there is no stored score to set.
func (h *Handler) UpdateIPAddressReputationScore(ctx context.Context, _ *gen.UpdateIPAddressReputationScoreRequest, params gen.UpdateIPAddressReputationScoreParams) (gen.UpdateIPAddressReputationScoreRes, error) {
	err := h.svc.SetAddressReputation(ctx, uuid.UUID(params.PoolID), uuid.UUID(params.IPAddressID))
	return api.Fail[gen.UpdateIPAddressReputationScoreRes](ctx, h.errs, err), nil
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
		TenantSlug: string(req.TenantSlug), PoolID: uuid.UUID(req.PoolID), Ref: req.Ref.Or(""),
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
	lease, err := h.svc.GetLease(ctx, string(params.TenantSlug), uuid.UUID(params.PoolID))
	if err != nil {
		return api.Fail[gen.GetDedicatedIPLeaseRes](ctx, h.errs, err), nil
	}
	return &gen.GetDedicatedIPLeaseOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPILease(lease)}, nil
}

// DeleteDedicatedIPLease ends a lease once its pool is draining.
func (h *Handler) DeleteDedicatedIPLease(ctx context.Context, params gen.DeleteDedicatedIPLeaseParams) (gen.DeleteDedicatedIPLeaseRes, error) {
	if err := h.svc.DeleteLease(ctx, string(params.TenantSlug), uuid.UUID(params.PoolID)); err != nil {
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
	in.WarmupStartRateDay = optFloat(req.WarmupStartRatePerDay)
	in.WarmupMaxRateDay = optFloat(req.WarmupMaxRatePerDay)
	if value, ok := req.WarmupDurationSeconds.Get(); ok {
		in.WarmupDurationSecs = &value
	}
	if value, ok := req.MaxConcurrency.Get(); ok {
		in.MaxConcurrency = &value
	}
	return in
}

func optFloat(value gen.OptFloat64) *float64 {
	if v, ok := value.Get(); ok {
		return &v
	}
	return nil
}

// toAPIPool is a pool as the API shows it. A pool is dedicated exactly when it has a lease.
func (h *Handler) toAPIPool(ctx context.Context, pool db.IpPool) (gen.IPPool, error) {
	poolType, err := h.svc.PoolType(ctx, pool.ID)
	if err != nil {
		return gen.IPPool{}, err
	}
	return gen.IPPool{
		ID:         stduuid.UUID(pool.ID),
		Name:       pool.Name,
		PoolType:   gen.IPPoolPoolType(poolType),
		StreamType: gen.IPPoolStreamType(pool.StreamType),
		Status:     gen.IPPoolStatus(pool.Status),
	}, nil
}

// toAPIAddress is an address as the API shows it. The stored per-address reputation and the old
// per-IP warmup parameters are gone: reputation is measured, and warmup comes from the schedule, so
// the fields the contract still requires carry zero.
func toAPIAddress(address db.IpAddress) gen.IPAddress {
	out := gen.IPAddress{
		ID:        stduuid.UUID(address.ID),
		IPAddress: address.IpAddress.String(),
		Status:    gen.IPAddressStatus(address.Status),
	}
	if address.PoolID.Valid {
		out.PoolID = stduuid.UUID(address.PoolID.Bytes)
	}
	if address.WarmupStartedAt.Valid {
		out.WarmupStartedAt.SetTo(address.WarmupStartedAt.Time.UTC())
	} else {
		out.WarmupStartedAt.SetToNull()
	}
	return out
}

// toAPIAgent is an edge agent as the API shows it. The credential and enrollment token are never
// part of this view: both are shown once, by the operation that mints them.
func toAPIAgent(agent db.EdgeAgent) gen.EdgeAgent {
	out := gen.EdgeAgent{
		ID:               stduuid.UUID(agent.ID),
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
		TenantID:   stduuid.UUID(lease.TenantID),
		TenantSlug: gen.TenantSlug(lease.TenantSlug),
		PoolID:     stduuid.UUID(lease.PoolID),
		Ref:        lease.Ref,
	}
}
