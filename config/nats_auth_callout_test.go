// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveNATSAuthCalloutAppliesSharedBudgetDefaults(t *testing.T) {
	cfg, err := ResolveNATSAuthCallout(NATSAuthCallout{
		IssuerSeedRef: SecretRef{Path: "services/{service}/keys", Field: "issuer_seed"},
		XKeySeedRef:   SecretRef{Path: "services/{service}/keys", Field: "xkey_seed"},
	})
	require.NoError(t, err)

	assert.Equal(t, DefaultNATSAuthCalloutAccount, cfg.Account)
	assert.Equal(t, DefaultNATSAuthCalloutJWTLifetimeSeconds, cfg.JWTLifetimeSeconds)
	assert.Equal(t, DefaultNATSAuthCalloutCacheTTLSeconds, cfg.CacheTTLSeconds)
	assert.Equal(t, DefaultNATSAuthCalloutCacheEntries, cfg.CacheEntries)

	// The policy values mirror the submission source-abuse defaults so the two
	// surfaces behave consistently, but the identity is this service's own: the
	// budget is keyed by credential username, not by client address.
	assert.Equal(t, float64(DefaultSMTPSubmissionFailedAuthRate), cfg.FailedAuth.RatePerMinute)
	assert.Equal(t, DefaultSMTPSubmissionFailedAuthBurst, cfg.FailedAuth.Burst)
	assert.Equal(t, DefaultSMTPSubmissionAuthLockoutSeconds, cfg.FailedAuth.LockoutSeconds)
	assert.Equal(t, DefaultNATSAuthCalloutValkeyKeyPrefix, cfg.Valkey.KeyPrefix)
	// The namespace must not be the submission service's source-key namespace: the
	// identities differ, and reading one as the other would mix two budgets.
	assert.NotEqual(t, DefaultSMTPSubmissionSourceAbuseValkeyKeyPrefix, cfg.Valkey.KeyPrefix)
	assert.Equal(t, "{nats-auth-callout-budget}", cfg.Valkey.HashTag)
	assert.NotEqual(t, "{submission-source-abuse}", cfg.Valkey.HashTag)
	assert.Equal(t, []string{DefaultSMTPSubmissionSourceAbuseValkeyAddress}, cfg.Valkey.Addresses)
}

func TestResolveNATSAuthCalloutRejectsCacheOutlivingTheJWT(t *testing.T) {
	// A cache entry may not outlive the JWT it justifies: otherwise a revoked key
	// could be admitted for a replacement connection that should itself expire
	// sooner.
	_, err := ResolveNATSAuthCallout(NATSAuthCallout{
		JWTLifetimeSeconds: 60,
		CacheTTLSeconds:    120,
		IssuerSeedRef:      SecretRef{Path: "services/{service}/keys", Field: "issuer_seed"},
		XKeySeedRef:        SecretRef{Path: "services/{service}/keys", Field: "xkey_seed"},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cache_ttl_seconds must not exceed")
}

func TestResolveNATSAuthCalloutRequiresSeedReferences(t *testing.T) {
	_, err := ResolveNATSAuthCallout(NATSAuthCallout{
		XKeySeedRef: SecretRef{Path: "services/{service}/keys", Field: "xkey_seed"},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "issuer_seed_ref must be set")

	_, err = ResolveNATSAuthCallout(NATSAuthCallout{
		IssuerSeedRef: SecretRef{Path: "services/{service}/keys", Field: "issuer_seed"},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "xkey_seed_ref must be set")
}

func TestLoadRejectsInlineCalloutSeeds(t *testing.T) {
	// Inline secret values are the failure mode the reference mechanism exists to
	// prevent, so they are rejected rather than quietly used.
	cfg := App{}
	cfg.NATSAuthCallout.IssuerSeed = "SAAB..."
	require.Error(t, rejectInlineSecrets(cfg))

	cfg = App{}
	cfg.NATSAuthCallout.XKeySeed = "SXAB..."
	require.Error(t, rejectInlineSecrets(cfg))

	cfg = App{}
	cfg.NATSAuthCallout.Valkey.Password = "hunter2"
	require.Error(t, rejectInlineSecrets(cfg))
}
