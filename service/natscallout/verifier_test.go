// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	messaging "corbie.sh/bus"
	"corbie.sh/credentials"
)

// fakeStore returns canned candidates and records how often it was asked.
type fakeStore struct {
	mu         sync.Mutex
	candidates []CredentialCandidate
	err        error
	calls      int
}

func (s *fakeStore) ListListenerCredentialsByUsername(context.Context, string) ([]CredentialCandidate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return append([]CredentialCandidate(nil), s.candidates...), nil
}

func (s *fakeStore) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// candidate builds an listener credential row whose hash verifies the given secret.
func candidate(t *testing.T, secret, tenantID, listenerID, listenerType string, enabled bool) CredentialCandidate {
	t.Helper()
	hash, err := credentials.Hash(secret)
	require.NoError(t, err)
	return CredentialCandidate{
		SecretHash:           hash,
		TenantID:             tenantID,
		ListenerID:           listenerID,
		ListenerType:         listenerType,
		NotificationsEnabled: enabled,
	}
}

func newTestVerifier(t *testing.T, store Store, lockouts Lockouts, ttl time.Duration) *Verifier {
	t.Helper()
	verifier, err := NewVerifier(store, lockouts, VerifierConfig{CacheTTL: ttl, CacheEntries: 16})
	require.NoError(t, err)
	return verifier
}

func TestVerifierResolvesExactlyOneListenerForBothListenerTypes(t *testing.T) {
	for _, listenerType := range []string{ListenerTypeSubmission, ListenerTypeMTA} {
		t.Run(listenerType, func(t *testing.T) {
			store := &fakeStore{candidates: []CredentialCandidate{
				candidate(t, "correct-secret", "tenant-1", "listener-1", listenerType, true),
			}}
			verifier := newTestVerifier(t, store, nil, time.Minute)

			grant, err := verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "correct-secret"})
			require.NoError(t, err)
			assert.Equal(t, Grant{TenantID: "tenant-1", ListenerID: "listener-1"}, grant)
		})
	}
}

func TestVerifierRejectsUnknownAndAmbiguousCredentials(t *testing.T) {
	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "first-secret", "tenant-1", "listener-1", ListenerTypeSubmission, true),
		candidate(t, "second-secret", "tenant-2", "listener-2", ListenerTypeSubmission, true),
	}}
	verifier := newTestVerifier(t, store, nil, time.Minute)

	_, err := verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "wrong-secret"})
	require.ErrorIs(t, err, ErrInvalidCredentials)

	// Two candidates cannot both verify unless a secret was reused, which is the
	// ambiguous case: admitting either one would be a coin flip.
	ambiguousStore := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "shared-secret", "tenant-1", "listener-1", ListenerTypeSubmission, true),
		candidate(t, "shared-secret", "tenant-2", "listener-2", ListenerTypeMTA, true),
	}}
	ambiguous := newTestVerifier(t, ambiguousStore, nil, time.Minute)
	_, err = ambiguous.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "shared-secret"})
	require.ErrorIs(t, err, ErrAmbiguousCredentials)
}

func TestVerifierRejectsListenerWithoutNotificationsEnabled(t *testing.T) {
	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeMTA, false),
	}}
	verifier := newTestVerifier(t, store, nil, time.Minute)

	_, err := verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "correct-secret"})
	require.ErrorIs(t, err, ErrNotificationsDisabled)
}

func TestVerifierCachesSuccessButNeverCachesFailure(t *testing.T) {
	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeSubmission, true),
	}}
	verifier := newTestVerifier(t, store, nil, time.Minute)

	_, err := verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "correct-secret"})
	require.NoError(t, err)
	_, err = verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "correct-secret"})
	require.NoError(t, err)
	assert.Equal(t, 1, store.callCount(), "a successful verification within the cache TTL must not re-read the store")

	// A failure is never cached: every attempt consults the store again, so a
	// key enabled after a failed attempt is admitted on the next try.
	_, err = verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "wrong-secret"})
	require.ErrorIs(t, err, ErrInvalidCredentials)
	_, err = verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "wrong-secret"})
	require.ErrorIs(t, err, ErrInvalidCredentials)
	assert.Equal(t, 3, store.callCount())
}

func TestVerifierCacheHitsOnlyForTheSameSecret(t *testing.T) {
	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeSubmission, true),
	}}
	verifier := newTestVerifier(t, store, nil, time.Minute)

	_, err := verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "correct-secret"})
	require.NoError(t, err)
	grant, err := verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "correct-secret"})
	require.NoError(t, err)
	assert.Equal(t, Grant{TenantID: "tenant-1", ListenerID: "listener-1"}, grant)
	assert.Equal(t, 1, store.callCount(), "the same credential must hit the cache")

	_, err = verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "other-secret"})
	require.ErrorIs(t, err, ErrInvalidCredentials)
	assert.Equal(t, 2, store.callCount(), "a different secret under the same prefix must miss the cache")
}

// The cache key's secret digest is an HMAC under a key each verifier draws at
// construction, so a digest read out of one process's memory cannot be matched
// against guesses without that key.
func TestVerifierCacheKeyIsKeyedPerVerifier(t *testing.T) {
	first := newTestVerifier(t, &fakeStore{}, nil, time.Minute)
	second := newTestVerifier(t, &fakeStore{}, nil, time.Minute)

	key := first.cacheKey("crb_key", "correct-secret")
	assert.Equal(t, key, first.cacheKey("crb_key", "correct-secret"), "one verifier must derive a stable key")
	assert.NotEqual(t, key, second.cacheKey("crb_key", "correct-secret"), "two verifiers must not share a digest key")
	assert.NotEqual(t, key, first.cacheKey("crb_key", "other-secret"))

	unkeyed := sha256.Sum256([]byte("correct-secret"))
	assert.NotContains(t, key, hex.EncodeToString(unkeyed[:]), "the key must not carry an unkeyed digest of the secret")
}

func TestVerifierNotBuiltByNewVerifierRefusesToDigestSecrets(t *testing.T) {
	verifier := &Verifier{}

	assert.Panics(t, func() { verifier.cacheKey("crb_key", "correct-secret") },
		"a verifier without a digest key must not fall back to an unkeyed digest")
}

func TestVerifierCacheExpiryBoundsRevocationLatency(t *testing.T) {
	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeSubmission, true),
	}}
	verifier := newTestVerifier(t, store, nil, 30*time.Second)

	now := time.Now()
	verifier.now = func() time.Time { return now }

	_, err := verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "correct-secret"})
	require.NoError(t, err)
	assert.Equal(t, 1, store.callCount())

	now = now.Add(31 * time.Second)
	_, err = verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "correct-secret"})
	require.NoError(t, err)
	assert.Equal(t, 2, store.callCount(), "an expired cache entry must be re-verified")
}

func TestVerifierFailureBudgetIsScopedToTheCredential(t *testing.T) {
	// The budget is keyed by listener credential prefix and stored in Valkey, so the literal
	// key strings are the contract: they are what makes the counter shared across
	// callout replicas and isolated between credentials.
	assert.Equal(t, "nats-auth-callout:key:crb_tx_a1b2:auth_failure", CredentialKey("crb_tx_a1b2", AuthFailureKind))
	assert.Equal(t, "nats-auth-callout:key:crb_tx_a1b2:auth_lock", CredentialKey("crb_tx_a1b2", AuthLockKind))
	assert.Equal(t, "nats-auth-callout:key:unknown:auth_lock", CredentialKey("  ", AuthLockKind))

	budget, err := NewMemoryLockouts(LockoutPolicy{
		LockoutDuration: time.Minute,
		RatePerMinute:   1,
		Burst:           2,
	})
	require.NoError(t, err)

	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeSubmission, true),
		candidate(t, "other-secret", "tenant-2", "listener-2", ListenerTypeMTA, true),
	}}
	verifier := newTestVerifier(t, store, budget, time.Second)
	ctx := context.Background()
	cred := Credential{Prefix: "crb_key", Secret: "wrong-secret"}

	_, err = verifier.Verify(ctx, cred)
	require.ErrorIs(t, err, ErrInvalidCredentials)
	_, err = verifier.Verify(ctx, cred)
	require.ErrorIs(t, err, ErrInvalidCredentials)

	// The third failure exceeds the burst and locks the credential.
	_, err = verifier.Verify(ctx, cred)
	require.ErrorIs(t, err, ErrCredentialLocked)

	locked, err := budget.Locked(ctx, "crb_key")
	require.NoError(t, err)
	assert.True(t, locked, "exceeding the budget must lock the credential")

	// Even the correct secret is refused while the lock holds, and without a
	// store lookup: a locked credential cannot be used to hammer the database.
	callsBefore := store.callCount()
	_, err = verifier.Verify(ctx, Credential{Prefix: "crb_key", Secret: "correct-secret"})
	require.ErrorIs(t, err, ErrCredentialLocked)
	assert.Equal(t, callsBefore, store.callCount(), "a locked credential must be refused without a store lookup")

	// Another credential is unaffected: the identity is the credential, not the
	// client address, so one attacker cannot lock out other clients.
	grant, err := verifier.Verify(ctx, Credential{Prefix: "crb_other", Secret: "other-secret"})
	require.NoError(t, err)
	assert.Equal(t, Grant{TenantID: "tenant-2", ListenerID: "listener-2"}, grant)
}

func TestVerifierFailsClosedWhenTheBudgetIsUnavailable(t *testing.T) {
	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeSubmission, true),
	}}
	verifier := newTestVerifier(t, store, failingLockouts{err: errors.New("valkey unavailable")}, time.Minute)

	_, err := verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "correct-secret"})
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrInvalidCredentials)
}

// failingLockouts reports an unavailable budget.
type failingLockouts struct{ err error }

func (f failingLockouts) Locked(context.Context, string) (bool, error) { return false, f.err }

func (f failingLockouts) RecordFailure(context.Context, string) (bool, error) { return false, f.err }

func TestVerifierReportsStoreFailure(t *testing.T) {
	store := &fakeStore{err: errors.New("database unavailable")}
	verifier := newTestVerifier(t, store, nil, time.Minute)

	_, err := verifier.Verify(context.Background(), Credential{Prefix: "crb_key", Secret: "correct-secret"})
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrInvalidCredentials)
}

func TestClientNotifyDurableAndSubjectHelpersAgreeWithVerifierGrant(t *testing.T) {
	// A guard against drift between the permission set and the messaging
	// contract: the durable named in the grant must be the stream's durable
	// naming, not a second convention invented here.
	grant := Grant{TenantID: "tenant-1", ListenerID: "listener-1"}
	perms := permissionsFor(grant)

	durable := messaging.ClientNotifyDurableName(grant.ListenerID)
	assert.Equal(t, "notify-listener-1", durable)
	for _, subject := range perms.Pub.Allow {
		if subject == "$JS.API.INFO" {
			continue
		}
		assert.Contains(t, subject, messaging.ClientNotifyStreamName, "every consumer subject must name the notification stream")
	}
	assert.Contains(t, perms.Pub.Allow[1], durable)
}

func TestPermissionsUseTheTierApiPrefixAndCarryNoCreateRight(t *testing.T) {
	// A client connects directly to the tier that holds its consumer, so its granted
	// subjects use that server's own $JS.API prefix. A domain in the subject is only
	// mapped when it crosses a leafnode or gateway, so a domain-qualified grant here
	// would be permitted by the allow list and then answered by nobody — a request that
	// times out rather than a refusal.
	grant := Grant{TenantID: "tenant-1", ListenerID: "listener-1"}
	perms := permissionsFor(grant)

	durable := messaging.ClientNotifyDurableName(grant.ListenerID)
	assert.ElementsMatch(t, []string{
		"$JS.API.INFO",
		"$JS.API.CONSUMER.MSG.NEXT.CLIENT_NOTIFY." + durable,
		"$JS.API.CONSUMER.INFO.CLIENT_NOTIFY." + durable,
		"$JS.ACK.CLIENT_NOTIFY." + durable + ".>",
	}, perms.Pub.Allow)

	for _, subject := range perms.Pub.Allow {
		assert.NotContains(t, subject, "$JS.corbie.", "no granted subject may name the hub's domain")
		assert.NotContains(t, subject, "corbie-client", "no granted subject may name the tier's domain either")
		// Stream and consumer lifecycle belong to nats-bootstrap and the control plane.
		assert.NotContains(t, subject, "CONSUMER.CREATE")
		assert.NotContains(t, subject, "CONSUMER.DELETE")
		assert.NotContains(t, subject, "STREAM.")
	}
	// Acknowledgements are the one subject the server sets without a domain, so the
	// grant names none: a domain-qualified acknowledgement would refuse every
	// acknowledgement and the events would be redelivered until they aged out.
	ack := "$JS.ACK." + messaging.ClientNotifyStreamName + "." + durable + ".>"
	assert.Contains(t, perms.Pub.Allow, ack)
}
