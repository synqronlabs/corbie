// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/synqronlabs/raven/sasl"

	"corbie.sh/config"
	"corbie.sh/credentials"

	db "corbie.sh/store/postgres/gen"
	dbclone "corbie.sh/store/postgres/rowclone"
)

func TestAuthVerifierCachesSuccessfulCredentials(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	passwordHash, err := credentials.Hash("dev-secret")
	require.NoError(t, err)

	store := &countingSubmissionStore{
		credentialsByUsername: map[string][]db.ListenerCredential{
			"crb_tx_demo": {{
				TenantID:   tenantID,
				ListenerID: listenerID,
				Username:   "crb_tx_demo",
				SecretHash: passwordHash,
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

	verifier, err := newAuthVerifier(store)
	require.NoError(t, err)
	creds := &sasl.Credentials{
		AuthenticationID: "crb_tx_demo",
		Password:         "dev-secret",
	}

	resolved, err := verifier.Verify(context.Background(), creds)
	require.NoError(t, err)
	require.Equal(t, tenantID, resolved.tenantID)

	resolved, err = verifier.Verify(context.Background(), creds)
	require.NoError(t, err)
	assert.Equal(t, tenantID, resolved.tenantID)
	assert.Equal(t, 1, store.credentialLookups)
	assert.Equal(t, 1, store.listenerLookups)
}

func TestAuthVerifierCacheMissesForADifferentPassword(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	store := singleCredentialStore(t, tenantID, listenerID, "dev-secret")
	verifier, err := newAuthVerifier(store)
	require.NoError(t, err)

	_, err = verifier.Verify(context.Background(), &sasl.Credentials{AuthenticationID: "crb_tx_demo", Password: "dev-secret"})
	require.NoError(t, err)
	_, err = verifier.Verify(context.Background(), &sasl.Credentials{AuthenticationID: "crb_tx_demo", Password: "other-secret"})
	require.ErrorIs(t, err, errInvalidCredentials)
	assert.Equal(t, 2, store.credentialLookups, "a different password must not be served from the cache")
}

// The password digest in the cache key is an HMAC under a key each verifier draws at construction,
// so a digest read out of one process's memory cannot be matched against guesses without that key.
func TestAuthResultCacheKeyIsKeyedPerVerifier(t *testing.T) {
	first, err := newAuthResultCache()
	require.NoError(t, err)
	second, err := newAuthResultCache()
	require.NoError(t, err)

	key := first.key("crb_tx_demo", "dev-secret")
	assert.Equal(t, key, first.key("crb_tx_demo", "dev-secret"), "one cache must derive a stable key")
	assert.NotEqual(t, key.passwordDigest, second.key("crb_tx_demo", "dev-secret").passwordDigest, "two caches must not share a digest key")
	assert.NotEqual(t, key, first.key("crb_tx_demo", "other-secret"))
	assert.NotEqual(t, sha256.Sum256([]byte("dev-secret")), key.passwordDigest, "the key must not be an unkeyed digest of the password")
}

func TestAuthResultCacheWithoutADigestKeyRefusesToDigestPasswords(t *testing.T) {
	cache := &authResultCache{}

	assert.Panics(t, func() { cache.key("crb_tx_demo", "dev-secret") },
		"a cache without a digest key must not fall back to an unkeyed digest")
}

// A verifier built as a zero value has no cache, so it never derives a password digest and checks
// every attempt against the store.
func TestAuthVerifierWithoutACacheVerifiesEveryAttempt(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	store := singleCredentialStore(t, tenantID, listenerID, "dev-secret")
	verifier := databaseAuthVerifier{queries: store}
	creds := &sasl.Credentials{AuthenticationID: "crb_tx_demo", Password: "dev-secret"}

	for range 2 {
		resolved, err := verifier.Verify(context.Background(), creds)
		require.NoError(t, err)
		assert.Equal(t, tenantID, resolved.tenantID)
	}
	assert.Equal(t, 2, store.credentialLookups)
}

func singleCredentialStore(t *testing.T, tenantID, listenerID uuid.UUID, password string) *countingSubmissionStore {
	t.Helper()
	passwordHash, err := credentials.Hash(password)
	require.NoError(t, err)
	return &countingSubmissionStore{
		credentialsByUsername: map[string][]db.ListenerCredential{
			"crb_tx_demo": {{TenantID: tenantID, ListenerID: listenerID, Username: "crb_tx_demo", SecretHash: passwordHash}},
		},
		listeners: map[uuid.UUID]db.Listener{
			listenerID: {ID: listenerID, TenantID: tenantID, ListenerType: listenerType, StreamType: "transactional"},
		},
	}
}

func TestCachedSubmissionStoreCachesPositiveLookups(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	domainStatus := verifiedSendingDomainStatus

	store := &countingSubmissionStore{
		credentialsByUsername: map[string][]db.ListenerCredential{
			"crb_tx_demo": {{Username: "crb_tx_demo"}},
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
		poolsByStream: map[string][]db.ListIPPoolsByStreamTypeRow{
			"transactional": {{IpPool: db.IpPool{ID: uuid.New(), Name: "shared-a", StreamType: "transactional"}}},
		},
		recipientSetRows: map[uuid.UUID][]db.ListRecipientSetMembersByTenantRow{
			tenantID: {{SetRef: "vip", EmailAddress: "user@example.com"}},
		},
	}

	cached := newCachedSubmissionStore(store)
	ctx := context.Background()

	credentials, err := cached.ListListenerCredentialsByUsername(ctx, "crb_tx_demo")
	require.NoError(t, err)
	require.Len(t, credentials, 1)
	credentials[0].Username = "mutated"

	credentials, err = cached.ListListenerCredentialsByUsername(ctx, "crb_tx_demo")
	require.NoError(t, err)
	assert.Equal(t, "crb_tx_demo", credentials[0].Username)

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
	pools[0].IpPool.Name = "mutated"

	pools, err = cached.ListIPPoolsByStreamType(ctx, "transactional")
	require.NoError(t, err)
	assert.Equal(t, "shared-a", pools[0].IpPool.Name)

	snapshot, err := cached.RecipientSetSnapshot(ctx, tenantID)
	require.NoError(t, err)
	require.Contains(t, snapshot, "vip")
	snapshot["vip"]["mutated@example.com"] = struct{}{}

	snapshot, err = cached.RecipientSetSnapshot(ctx, tenantID)
	require.NoError(t, err)
	_, mutated := snapshot["vip"]["mutated@example.com"]
	assert.False(t, mutated)

	assert.Equal(t, 1, store.credentialLookups)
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
				ListenerID: listenerID,
				DomainID:   domainID,
				DomainName: "example.test",
			}},
		},
	}
	cached := newCachedSubmissionStore(store)

	first, err := cached.ListSubmissionListenerDomainGrants(context.Background(), listenerID)
	require.NoError(t, err)
	require.Len(t, first, 1)
	first[0].DomainName = "mutated.test"

	second, err := cached.ListSubmissionListenerDomainGrants(context.Background(), listenerID)
	require.NoError(t, err)
	require.Len(t, second, 1)
	assert.Equal(t, "example.test", second[0].DomainName)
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
		poolsByStream: map[string][]db.ListIPPoolsByStreamTypeRow{
			"transactional": nil,
		},
	}
	cached := newCachedSubmissionStore(store)
	ctx := context.Background()

	pools, err := cached.ListIPPoolsByStreamType(ctx, "transactional")
	require.NoError(t, err)
	assert.Empty(t, pools)

	store.poolsByStream["transactional"] = []db.ListIPPoolsByStreamTypeRow{
		{IpPool: db.IpPool{ID: uuid.New(), Name: "shared-a", StreamType: "transactional"}},
	}

	pools, err = cached.ListIPPoolsByStreamType(ctx, "transactional")
	require.NoError(t, err)
	require.Len(t, pools, 1)
	assert.Equal(t, "shared-a", pools[0].IpPool.Name)
	assert.Equal(t, 2, store.ipPoolLookups)
}

type countingSubmissionStore struct {
	credentialsByUsername map[string][]db.ListenerCredential
	listeners             map[uuid.UUID]db.Listener
	domains               map[submissionDomainCacheKey]db.Domain
	domainPolicies        map[uuid.UUID][]db.ListSubmissionListenerDomainGrantsRow
	poolsByStream         map[string][]db.ListIPPoolsByStreamTypeRow
	recipientSetRows      map[uuid.UUID][]db.ListRecipientSetMembersByTenantRow

	credentialLookups   int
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

func (s *countingSubmissionStore) ListListenerCredentialsByUsername(_ context.Context, username string) ([]db.ListenerCredential, error) {
	s.credentialLookups++
	return dbclone.ListenerCredentials(s.credentialsByUsername[username]), nil
}

func (s *countingSubmissionStore) ListIPPoolsByStreamType(_ context.Context, streamType string) ([]db.ListIPPoolsByStreamTypeRow, error) {
	s.ipPoolLookups++
	return dbclone.IPPools(s.poolsByStream[streamType]), nil
}

func (s *countingSubmissionStore) GetIPPool(_ context.Context, poolID uuid.UUID) (db.IpPool, error) {
	return db.IpPool{ID: poolID, Status: "active"}, nil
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

func (s *countingSubmissionStore) GetTenantHolds(context.Context, uuid.UUID) (db.GetTenantHoldsRow, error) {
	return db.GetTenantHoldsRow{}, nil
}

type countingTenantStateStore struct {
	countingSubmissionStore
	suspended, paused             bool
	suspendedLookups, pauseLookup int
}

func (s *countingTenantStateStore) GetTenantHolds(context.Context, uuid.UUID) (db.GetTenantHoldsRow, error) {
	s.suspendedLookups++
	s.pauseLookup++
	return db.GetTenantHoldsRow{Access: s.suspended, Outbound: s.paused}, nil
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

// testAuthVerifier builds the database verifier, failing the test if its cache cannot be keyed.
func testAuthVerifier(t *testing.T, queries authStore) authVerifier {
	t.Helper()
	verifier, err := newAuthVerifier(queries)
	require.NoError(t, err)
	return verifier
}
