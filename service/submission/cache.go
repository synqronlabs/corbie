package submission

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/golang-lru/v2/expirable"

	"corbie.sh/routing/recipientsets"
	db "corbie.sh/store/postgres/gen"
	dbclone "corbie.sh/store/postgres/rowclone"
)

const (
	submissionAPIKeyCacheSize = 2048
	submissionAPIKeyTTL       = time.Minute

	submissionListenerCacheSize = 1024
	submissionListenerTTL       = 5 * time.Minute

	submissionDomainCacheSize = 4096
	submissionDomainTTL       = 2 * time.Minute

	submissionDomainPolicyCacheSize = 1024
	submissionDomainPolicyTTL       = 2 * time.Minute

	submissionThrottlePolicyCacheSize = 4096
	submissionThrottlePolicyTTL       = 10 * time.Second

	submissionRecipientSetCacheSize = 4096
	submissionRecipientSetTTL       = 30 * time.Second

	submissionAuthResultCacheSize = 4096
	submissionAuthResultTTL       = time.Minute

	// Tenant suspension and the outbound abuse pause gate every MAIL, so they
	// are cached briefly: a suspension or pause reaches every replica within
	// submissionTenantStateTTL, matching the MTA's suspension cache.
	submissionTenantStateCacheSize = 4096
	submissionTenantStateTTL       = 5 * time.Second

	// The shared IP pool list routes tasks. A pool leaves it when it starts
	// draining, and egress keeps delivering draining pools, so a briefly stale
	// list never strands a task.
	submissionIPPoolCacheSize = 64
	submissionIPPoolTTL       = 5 * time.Second
)

type submissionQueryStore interface {
	authStore
	ruleStore
	ipPoolQuerier
	submissionThrottlePolicyQueryStore
}

type submissionThrottlePolicyQueryStore interface {
	GetTenantSubmissionThrottlePolicy(context.Context, uuid.UUID) (db.GetTenantSubmissionThrottlePolicyRow, error)
}

type abuseControlStore interface {
	IsTenantOutboundAbusePaused(context.Context, uuid.UUID) (bool, error)
}

type tenantSuspensionStore interface {
	IsTenantSuspended(context.Context, uuid.UUID) (bool, error)
}

type recipientSetMemberQueryStore interface {
	ListRecipientSetMembersByTenant(context.Context, uuid.UUID) ([]db.ListRecipientSetMembersByTenantRow, error)
}

type recipientSetSnapshotResolver interface {
	RecipientSetSnapshot(context.Context, uuid.UUID) (recipientsets.Snapshot, error)
}

type cachedSubmissionStore struct {
	queries        submissionQueryStore
	apiKeys        *expirable.LRU[string, []db.ApiKey]
	listeners      *expirable.LRU[uuid.UUID, db.Listener]
	domains        *expirable.LRU[submissionDomainCacheKey, db.Domain]
	domainPolicies *expirable.LRU[uuid.UUID, []db.ListSubmissionListenerDomainGrantsRow]
	throttle       *expirable.LRU[uuid.UUID, tenantSubmissionThrottlePolicy]
	recipientSets  *expirable.LRU[uuid.UUID, recipientsets.Snapshot]
	suspended      *expirable.LRU[uuid.UUID, bool]
	abusePaused    *expirable.LRU[uuid.UUID, bool]
	ipPools        *expirable.LRU[string, []db.IpPool]
}

type submissionDomainCacheKey struct {
	tenantID   uuid.UUID
	domainName string
}

func newCachedSubmissionStore(queries submissionQueryStore) *cachedSubmissionStore {
	return &cachedSubmissionStore{
		queries:        queries,
		apiKeys:        expirable.NewLRU[string, []db.ApiKey](submissionAPIKeyCacheSize, nil, submissionAPIKeyTTL),
		listeners:      expirable.NewLRU[uuid.UUID, db.Listener](submissionListenerCacheSize, nil, submissionListenerTTL),
		domains:        expirable.NewLRU[submissionDomainCacheKey, db.Domain](submissionDomainCacheSize, nil, submissionDomainTTL),
		domainPolicies: expirable.NewLRU[uuid.UUID, []db.ListSubmissionListenerDomainGrantsRow](submissionDomainPolicyCacheSize, nil, submissionDomainPolicyTTL),
		throttle:       expirable.NewLRU[uuid.UUID, tenantSubmissionThrottlePolicy](submissionThrottlePolicyCacheSize, nil, submissionThrottlePolicyTTL),
		recipientSets:  expirable.NewLRU[uuid.UUID, recipientsets.Snapshot](submissionRecipientSetCacheSize, nil, submissionRecipientSetTTL),
		suspended:      expirable.NewLRU[uuid.UUID, bool](submissionTenantStateCacheSize, nil, submissionTenantStateTTL),
		abusePaused:    expirable.NewLRU[uuid.UUID, bool](submissionTenantStateCacheSize, nil, submissionTenantStateTTL),
		ipPools:        expirable.NewLRU[string, []db.IpPool](submissionIPPoolCacheSize, nil, submissionIPPoolTTL),
	}
}

// GetDomainByName returns the requested domain by name after verifying tenant ownership.
func (s *cachedSubmissionStore) GetDomainByName(ctx context.Context, arg db.GetDomainByNameParams) (db.Domain, error) {
	cacheKey := submissionDomainCacheKey{tenantID: arg.TenantID, domainName: arg.DomainName}
	if cached, ok := s.domains.Get(cacheKey); ok {
		return dbclone.Domain(cached), nil
	}

	resolved, err := s.queries.GetDomainByName(ctx, arg)
	if err != nil {
		return db.Domain{}, err
	}

	resolved = dbclone.Domain(resolved)
	if isVerifiedSendingDomain(resolved) {
		s.domains.Add(cacheKey, resolved)
	}
	return dbclone.Domain(resolved), nil
}

// ListSubmissionListenerDomainGrants lists submission listener domain grants visible to the calling tenant.
func (s *cachedSubmissionStore) ListSubmissionListenerDomainGrants(ctx context.Context, listenerID uuid.UUID) ([]db.ListSubmissionListenerDomainGrantsRow, error) {
	if cached, ok := s.domainPolicies.Get(listenerID); ok {
		return cloneSendingDomainGrantRows(cached), nil
	}

	grants, err := s.queries.ListSubmissionListenerDomainGrants(ctx, listenerID)
	if err != nil {
		return nil, err
	}
	grants = cloneSendingDomainGrantRows(grants)
	s.domainPolicies.Add(listenerID, grants)
	return cloneSendingDomainGrantRows(grants), nil
}

func cloneSendingDomainGrantRows(rows []db.ListSubmissionListenerDomainGrantsRow) []db.ListSubmissionListenerDomainGrantsRow {
	cloned := append([]db.ListSubmissionListenerDomainGrantsRow(nil), rows...)
	for index := range cloned {
		if cloned[index].DomainStatus != nil {
			status := *cloned[index].DomainStatus
			cloned[index].DomainStatus = &status
		}
	}
	return cloned
}

// GetListener returns the requested listener after verifying tenant ownership.
func (s *cachedSubmissionStore) GetListener(ctx context.Context, id uuid.UUID) (db.Listener, error) {
	if cached, ok := s.listeners.Get(id); ok {
		return dbclone.Listener(cached), nil
	}

	listener, err := s.queries.GetListener(ctx, id)
	if err != nil {
		return db.Listener{}, err
	}

	listener = dbclone.Listener(listener)
	s.listeners.Add(id, listener)
	return dbclone.Listener(listener), nil
}

// ListAPIKeysByPrefix lists aPI keys by prefix visible to the calling tenant.
func (s *cachedSubmissionStore) ListAPIKeysByPrefix(ctx context.Context, keyPrefix string) ([]db.ApiKey, error) {
	if cached, ok := s.apiKeys.Get(keyPrefix); ok {
		return dbclone.APIKeys(cached), nil
	}

	apiKeys, err := s.queries.ListAPIKeysByPrefix(ctx, keyPrefix)
	if err != nil {
		return nil, err
	}

	apiKeys = dbclone.APIKeys(apiKeys)
	s.apiKeys.Add(keyPrefix, apiKeys)
	return dbclone.APIKeys(apiKeys), nil
}

// ListIPPoolsByStreamType lists iP pools by stream type visible to the calling tenant.
func (s *cachedSubmissionStore) ListIPPoolsByStreamType(ctx context.Context, streamType string) ([]db.IpPool, error) {
	if cached, ok := s.ipPools.Get(streamType); ok {
		return dbclone.IPPools(cached), nil
	}
	pools, err := s.queries.ListIPPoolsByStreamType(ctx, streamType)
	if err != nil {
		return nil, err
	}
	// An empty list is not cached, so a newly provisioned pool is used
	// immediately rather than after the TTL.
	if len(pools) > 0 {
		s.ipPools.Add(streamType, dbclone.IPPools(pools))
	}

	return dbclone.IPPools(pools), nil
}

// GetIPPoolLifecycle returns the requested iP pool lifecycle after verifying tenant ownership.
func (s *cachedSubmissionStore) GetIPPoolLifecycle(ctx context.Context, poolID uuid.UUID) (string, error) {
	return s.queries.GetIPPoolLifecycle(ctx, poolID)
}

// GetDedicatedIPLease returns the requested dedicated IP lease after verifying tenant ownership.
func (s *cachedSubmissionStore) GetDedicatedIPLease(ctx context.Context, arg db.GetDedicatedIPLeaseParams) (db.DedicatedIpLease, error) {
	return s.queries.GetDedicatedIPLease(ctx, arg)
}

// GetTenantSubmissionThrottlePolicy returns the requested tenant submission throttle policy after verifying tenant ownership.
func (s *cachedSubmissionStore) GetTenantSubmissionThrottlePolicy(ctx context.Context, tenantID uuid.UUID) (tenantSubmissionThrottlePolicy, error) {
	if cached, ok := s.throttle.Get(tenantID); ok {
		return cached, nil
	}
	row, err := s.queries.GetTenantSubmissionThrottlePolicy(ctx, tenantID)
	if err != nil {
		return tenantSubmissionThrottlePolicy{}, err
	}
	policy := tenantSubmissionThrottlePolicy{
		BaseRecipientRatePerMinute: row.SubmissionBaseRecipientRatePerMinute,
		Burst:                      int(row.SubmissionBurst),
		MaxConcurrency:             int(row.SubmissionMaxConcurrency),
		MinRateMultiplier:          row.SubmissionMinRateMultiplier,
		ReputationScore:            row.ReputationScore,
	}
	s.throttle.Add(tenantID, policy)
	return policy, nil
}

// IsTenantOutboundAbusePaused implements the IsTenantOutboundAbusePaused control-plane operation for the calling tenant.
func (s *cachedSubmissionStore) IsTenantOutboundAbusePaused(ctx context.Context, tenantID uuid.UUID) (bool, error) {
	if cached, ok := s.abusePaused.Get(tenantID); ok {
		return cached, nil
	}
	queries, ok := s.queries.(abuseControlStore)
	if !ok {
		return false, fmt.Errorf("submission abuse-control query is unavailable")
	}
	paused, err := queries.IsTenantOutboundAbusePaused(ctx, tenantID)
	if err != nil {
		return false, err
	}
	s.abusePaused.Add(tenantID, paused)
	return paused, nil
}

// IsTenantSuspended implements the IsTenantSuspended control-plane operation for the calling tenant.
func (s *cachedSubmissionStore) IsTenantSuspended(ctx context.Context, tenantID uuid.UUID) (bool, error) {
	if cached, ok := s.suspended.Get(tenantID); ok {
		return cached, nil
	}
	queries, ok := s.queries.(tenantSuspensionStore)
	if !ok {
		return false, fmt.Errorf("submission tenant-state query is unavailable")
	}
	suspended, err := queries.IsTenantSuspended(ctx, tenantID)
	if err != nil {
		return false, err
	}
	s.suspended.Add(tenantID, suspended)
	return suspended, nil
}

// RecipientSetSnapshot implements the RecipientSetSnapshot control-plane operation for the calling tenant.
func (s *cachedSubmissionStore) RecipientSetSnapshot(ctx context.Context, tenantID uuid.UUID) (recipientsets.Snapshot, error) {
	if cached, ok := s.recipientSets.Get(tenantID); ok {
		return recipientsets.CloneSnapshot(cached), nil
	}
	queries, ok := s.queries.(recipientSetMemberQueryStore)
	if !ok {
		return recipientsets.Snapshot{}, nil
	}
	rows, err := queries.ListRecipientSetMembersByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	snapshot := recipientSetSnapshotFromRows(rows)
	s.recipientSets.Add(tenantID, recipientsets.CloneSnapshot(snapshot))
	return recipientsets.CloneSnapshot(snapshot), nil
}

func recipientSetSnapshotFromRows(rows []db.ListRecipientSetMembersByTenantRow) recipientsets.Snapshot {
	snapshot := make(recipientsets.Snapshot)
	for _, row := range rows {
		setRef := strings.TrimSpace(row.SetRef)
		if setRef == "" || row.EmailAddress == "" {
			continue
		}
		members := snapshot[setRef]
		if members == nil {
			members = make(map[string]struct{})
			snapshot[setRef] = members
		}
		members[row.EmailAddress] = struct{}{}
	}
	return snapshot
}
