package submission

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/synqronlabs/raven/sasl"

	"corbie.sh/apikeys"
	"corbie.sh/config"

	db "corbie.sh/store/postgres/gen"
	dbclone "corbie.sh/store/postgres/rowclone"
)

func TestAuthVerifierCachesSuccessfulCredentials(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	passwordHash, err := apikeys.Hash("dev-secret")
	require.NoError(t, err)

	store := &countingSubmissionStore{
		apiKeysByPrefix: map[string][]db.ApiKey{
			"mxr_tx_demo": {{
				TenantID:   tenantID,
				ListenerID: listenerID,
				KeyPrefix:  "mxr_tx_demo",
				KeyHash:    passwordHash,
			}},
		},
		listeners: map[uuid.UUID]db.Listener{
			listenerID: {
				ID:           listenerID,
				TenantID:     tenantID,
				ListenerType: listenerType,
				StreamType:   "transactional",
			},
		},
	}

	verifier := newAuthVerifier(store)
	creds := &sasl.Credentials{
		AuthenticationID: "mxr_tx_demo",
		Password:         "dev-secret",
	}

	resolved, err := verifier.Verify(context.Background(), creds)
	require.NoError(t, err)
	require.Equal(t, tenantID, resolved.tenantID)

	resolved, err = verifier.Verify(context.Background(), creds)
	require.NoError(t, err)
	assert.Equal(t, tenantID, resolved.tenantID)
	assert.Equal(t, 1, store.apiKeyLookups)
	assert.Equal(t, 1, store.listenerLookups)
}

func TestCachedSubmissionStoreCachesPositiveLookups(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	domainStatus := verifiedSendingDomainStatus

	store := &countingSubmissionStore{
		apiKeysByPrefix: map[string][]db.ApiKey{
			"mxr_tx_demo": {{KeyPrefix: "mxr_tx_demo"}},
		},
		listeners: map[uuid.UUID]db.Listener{
			listenerID: {
				ID:           listenerID,
				TenantID:     tenantID,
				ListenerType: listenerType,
			},
		},
		domains: map[submissionDomainCacheKey]db.Domain{
			{tenantID: tenantID, domainName: "example.test"}: {
				TenantID:       tenantID,
				DomainName:     "example.test",
				Status:         &domainStatus,
				SendingEnabled: true,
			},
		},
		poolsByStream: map[string][]db.IpPool{
			"transactional": {{ID: uuid.New(), Name: "shared-a", PoolType: ipPoolTypeShared, StreamType: "transactional"}},
		},
		recipientSetRows: map[uuid.UUID][]db.ListRecipientSetMembersByTenantRow{
			tenantID: {{SetRef: "vip", EmailAddress: "user@example.com"}},
		},
	}

	cached := newCachedSubmissionStore(store)
	ctx := context.Background()

	apiKeys, err := cached.ListAPIKeysByPrefix(ctx, "mxr_tx_demo")
	require.NoError(t, err)
	require.Len(t, apiKeys, 1)
	apiKeys[0].KeyPrefix = "mutated"

	apiKeys, err = cached.ListAPIKeysByPrefix(ctx, "mxr_tx_demo")
	require.NoError(t, err)
	assert.Equal(t, "mxr_tx_demo", apiKeys[0].KeyPrefix)

	listener, err := cached.GetListener(ctx, listenerID)
	require.NoError(t, err)
	listener.DisplayName = "mutated"

	listener, err = cached.GetListener(ctx, listenerID)
	require.NoError(t, err)
	assert.NotEqual(t, "mutated", listener.DisplayName)

	domain, err := cached.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: "example.test"})
	require.NoError(t, err)
	require.Equal(t, "example.test", domain.DomainName)
	domain.DomainName = "mutated.example.test"

	domain, err = cached.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: "example.test"})
	require.NoError(t, err)
	assert.Equal(t, "example.test", domain.DomainName)

	pools, err := cached.ListIPPoolsByStreamType(ctx, "transactional")
	require.NoError(t, err)
	require.Len(t, pools, 1)
	pools[0].Name = "mutated"

	pools, err = cached.ListIPPoolsByStreamType(ctx, "transactional")
	require.NoError(t, err)
	assert.Equal(t, "shared-a", pools[0].Name)

	snapshot, err := cached.RecipientSetSnapshot(ctx, tenantID)
	require.NoError(t, err)
	require.Contains(t, snapshot, "vip")
	snapshot["vip"]["mutated@example.com"] = struct{}{}

	snapshot, err = cached.RecipientSetSnapshot(ctx, tenantID)
	require.NoError(t, err)
	_, mutated := snapshot["vip"]["mutated@example.com"]
	assert.False(t, mutated)

	assert.Equal(t, 1, store.apiKeyLookups)
	assert.Equal(t, 1, store.listenerLookups)
	assert.Equal(t, 1, store.domainLookups)
	assert.Equal(t, 1, store.ipPoolLookups)
	assert.Equal(t, 1, store.recipientSetLookups)
}

func TestCachedSubmissionStoreCachesCompleteSendingDomainPolicies(t *testing.T) {
	listenerID := uuid.New()
	domainID := uuid.New()
	store := &countingSubmissionStore{
		domainPolicies: map[uuid.UUID][]db.ListSubmissionListenerDomainGrantsRow{
			listenerID: {{
				ListenerID:     listenerID,
				DomainID:       domainID,
				SubdomainScope: subdomainScopeExact,
			}},
		},
	}
	cached := newCachedSubmissionStore(store)

	first, err := cached.ListSubmissionListenerDomainGrants(context.Background(), listenerID)
	require.NoError(t, err)
	require.Len(t, first, 1)
	first[0].SubdomainScope = subdomainScopeIncludeSubdomains

	second, err := cached.ListSubmissionListenerDomainGrants(context.Background(), listenerID)
	require.NoError(t, err)
	require.Len(t, second, 1)
	assert.Equal(t, subdomainScopeExact, second[0].SubdomainScope)
	assert.Equal(t, 1, store.domainPolicyLookups)

	emptyListenerID := uuid.New()
	_, err = cached.ListSubmissionListenerDomainGrants(context.Background(), emptyListenerID)
	require.NoError(t, err)
	_, err = cached.ListSubmissionListenerDomainGrants(context.Background(), emptyListenerID)
	require.NoError(t, err)
	assert.Equal(t, 2, store.domainPolicyLookups)
}

func TestCachedSubmissionStoreDoesNotCacheUnverifiedDomains(t *testing.T) {
	tenantID := uuid.New()
	pendingStatus := "pending"
	verifiedStatus := verifiedSendingDomainStatus

	store := &countingSubmissionStore{
		domains: map[submissionDomainCacheKey]db.Domain{
			{tenantID: tenantID, domainName: "example.test"}: {
				TenantID:   tenantID,
				DomainName: "example.test",
				Status:     &pendingStatus,
			},
		},
	}
	cached := newCachedSubmissionStore(store)
	ctx := context.Background()

	domain, err := cached.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: "example.test"})
	require.NoError(t, err)
	require.NotNil(t, domain.Status)
	assert.Equal(t, "pending", *domain.Status)

	store.domains[submissionDomainCacheKey{tenantID: tenantID, domainName: "example.test"}] = db.Domain{
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         &verifiedStatus,
		SendingEnabled: true,
	}

	domain, err = cached.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: "example.test"})
	require.NoError(t, err)
	require.NotNil(t, domain.Status)
	assert.Equal(t, verifiedSendingDomainStatus, *domain.Status)
	assert.Equal(t, 2, store.domainLookups)
}

func TestCachedSubmissionStoreDoesNotCacheEmptyIPPools(t *testing.T) {
	store := &countingSubmissionStore{
		poolsByStream: map[string][]db.IpPool{
			"transactional": nil,
		},
	}
	cached := newCachedSubmissionStore(store)
	ctx := context.Background()

	pools, err := cached.ListIPPoolsByStreamType(ctx, "transactional")
	require.NoError(t, err)
	assert.Empty(t, pools)

	store.poolsByStream["transactional"] = []db.IpPool{
		{ID: uuid.New(), Name: "shared-a", PoolType: ipPoolTypeShared, StreamType: "transactional"},
	}

	pools, err = cached.ListIPPoolsByStreamType(ctx, "transactional")
	require.NoError(t, err)
	require.Len(t, pools, 1)
	assert.Equal(t, "shared-a", pools[0].Name)
	assert.Equal(t, 2, store.ipPoolLookups)
}

type countingSubmissionStore struct {
	apiKeysByPrefix  map[string][]db.ApiKey
	listeners        map[uuid.UUID]db.Listener
	domains          map[submissionDomainCacheKey]db.Domain
	domainPolicies   map[uuid.UUID][]db.ListSubmissionListenerDomainGrantsRow
	poolsByStream    map[string][]db.IpPool
	recipientSetRows map[uuid.UUID][]db.ListRecipientSetMembersByTenantRow

	apiKeyLookups       int
	listenerLookups     int
	domainLookups       int
	domainPolicyLookups int
	ipPoolLookups       int
	recipientSetLookups int
}

func (s *countingSubmissionStore) GetDomainByName(_ context.Context, arg db.GetDomainByNameParams) (db.Domain, error) {
	s.domainLookups++
	return dbclone.Domain(s.domains[submissionDomainCacheKey{tenantID: arg.TenantID, domainName: arg.DomainName}]), nil
}

func (s *countingSubmissionStore) ListSubmissionListenerDomainGrants(_ context.Context, listenerID uuid.UUID) ([]db.ListSubmissionListenerDomainGrantsRow, error) {
	s.domainPolicyLookups++
	return cloneSendingDomainGrantRows(s.domainPolicies[listenerID]), nil
}

func (s *countingSubmissionStore) GetListener(_ context.Context, id uuid.UUID) (db.Listener, error) {
	s.listenerLookups++
	return dbclone.Listener(s.listeners[id]), nil
}

func (s *countingSubmissionStore) ListAPIKeysByPrefix(_ context.Context, keyPrefix string) ([]db.ApiKey, error) {
	s.apiKeyLookups++
	return dbclone.APIKeys(s.apiKeysByPrefix[keyPrefix]), nil
}

func (s *countingSubmissionStore) ListIPPoolsByStreamType(_ context.Context, streamType string) ([]db.IpPool, error) {
	s.ipPoolLookups++
	return dbclone.IPPools(s.poolsByStream[streamType]), nil
}

func (s *countingSubmissionStore) GetIPPoolLifecycle(context.Context, uuid.UUID) (string, error) {
	return "active", nil
}

func (s *countingSubmissionStore) GetDedicatedIPLease(_ context.Context, arg db.GetDedicatedIPLeaseParams) (db.DedicatedIpLease, error) {
	return db.DedicatedIpLease{TenantID: arg.TenantID, PoolID: arg.PoolID}, nil
}

func (s *countingSubmissionStore) ListRecipientSetMembersByTenant(_ context.Context, tenantID uuid.UUID) ([]db.ListRecipientSetMembersByTenantRow, error) {
	s.recipientSetLookups++
	rows := append([]db.ListRecipientSetMembersByTenantRow(nil), s.recipientSetRows[tenantID]...)
	return rows, nil
}

func (s *countingSubmissionStore) GetTenantSubmissionThrottlePolicy(context.Context, uuid.UUID) (db.GetTenantSubmissionThrottlePolicyRow, error) {
	return db.GetTenantSubmissionThrottlePolicyRow{
		SubmissionBaseRecipientRatePerMinute: config.DefaultSMTPSubmissionThrottleRecipientRate,
		SubmissionBurst:                      int32(config.DefaultSMTPSubmissionThrottleBurst),
		SubmissionMaxConcurrency:             int32(config.DefaultSMTPSubmissionThrottleMaxConcurrency),
		SubmissionMinRateMultiplier:          config.DefaultSMTPSubmissionThrottleMinRateMultiplier,
		ReputationScore:                      100,
	}, nil
}

func (s *countingSubmissionStore) IsTenantOutboundAbusePaused(context.Context, uuid.UUID) (bool, error) {
	return false, nil
}

func (s *countingSubmissionStore) IsTenantSuspended(context.Context, uuid.UUID) (bool, error) {
	return false, nil
}

type countingTenantStateStore struct {
	countingSubmissionStore
	suspended, paused             bool
	suspendedLookups, pauseLookup int
}

func (s *countingTenantStateStore) IsTenantSuspended(context.Context, uuid.UUID) (bool, error) {
	s.suspendedLookups++
	return s.suspended, nil
}

func (s *countingTenantStateStore) IsTenantOutboundAbusePaused(context.Context, uuid.UUID) (bool, error) {
	s.pauseLookup++
	return s.paused, nil
}

// Suspension and the abuse pause gate every MAIL. They are cached for
// submissionTenantStateTTL, so repeated messages from one tenant cost one
// read per window rather than two per message.
func TestCachedSubmissionStoreCachesTenantStateBriefly(t *testing.T) {
	store := &countingTenantStateStore{}
	cached := newCachedSubmissionStore(store)
	ctx := context.Background()
	tenantID := uuid.New()

	for range 3 {
		suspended, err := cached.IsTenantSuspended(ctx, tenantID)
		require.NoError(t, err)
		assert.False(t, suspended)
		paused, err := cached.IsTenantOutboundAbusePaused(ctx, tenantID)
		require.NoError(t, err)
		assert.False(t, paused)
	}
	assert.Equal(t, 1, store.suspendedLookups)
	assert.Equal(t, 1, store.pauseLookup)
	assert.Equal(t, 5*time.Second, submissionTenantStateTTL, "a suspension must reach every replica within seconds")
}
