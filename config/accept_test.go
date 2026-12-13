// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validAccept() Accept {
	return Accept{
		Scratch:     AcceptScratch{Dir: " /var/lib/corbie/scratch/ ", MaxBytes: 1 << 30},
		MaxSessions: 100,
		PlatformSigning: SMTPForwarding{
			Domain: " Forward.Example.Test. ",
			ARC:    SMTPForwardingARC{Selector: "arc1", PrivateKey: "arc-key"},
			DSN:    SMTPForwardingDSN{Selector: "dsn1", PrivateKey: "dsn-key"},
			SRS: HMACKeyRing{ActiveKID: "k1", Keys: []HMACKey{
				{KID: " k1 ", Secret: "0123456789abcdef0123456789abcdef"},
			}},
		},
		RelayGrants: HMACKeyRing{ActiveKID: "g1", Keys: []HMACKey{
			{KID: " g1 ", Secret: "fedcba9876543210fedcba9876543210"},
		}},
	}
}

func TestResolveAcceptNormalizesAndDefaultsTheAuthServID(t *testing.T) {
	resolved, err := ResolveAccept(validAccept())
	require.NoError(t, err)

	assert.Equal(t, "/var/lib/corbie/scratch", resolved.Scratch.Dir)
	assert.Equal(t, "forward.example.test", resolved.PlatformSigning.Domain)
	assert.Equal(t, "forward.example.test", resolved.PlatformSigning.ARC.AuthServID)
	assert.Equal(t, "k1", resolved.PlatformSigning.SRS.Keys[0].KID)
	assert.Equal(t, "g1", resolved.RelayGrants.Keys[0].KID)
}

func TestResolveAcceptRejectsMissingSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*Accept)
		want   string
	}{
		"scratch dir":  {func(a *Accept) { a.Scratch.Dir = " " }, "accept.scratch.dir"},
		"scratch cap":  {func(a *Accept) { a.Scratch.MaxBytes = 0 }, "accept.scratch.max_bytes"},
		"session cap":  {func(a *Accept) { a.MaxSessions = 0 }, "accept.max_sessions"},
		"domain":       {func(a *Accept) { a.PlatformSigning.Domain = "" }, "accept.platform_signing.domain"},
		"arc key":      {func(a *Accept) { a.PlatformSigning.ARC.PrivateKey = "" }, "accept.platform_signing.arc.private_key"},
		"dsn selector": {func(a *Accept) { a.PlatformSigning.DSN.Selector = "" }, "accept.platform_signing.dsn.selector"},
		"srs ring":     {func(a *Accept) { a.PlatformSigning.SRS = HMACKeyRing{} }, "accept.platform_signing.srs"},
		"grant ring":   {func(a *Accept) { a.RelayGrants = HMACKeyRing{} }, "accept.relay_grants"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validAccept()
			tc.mutate(&cfg)
			_, err := ResolveAccept(cfg)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

func TestResolveAcceptSecretsReadsThePlatformKeys(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"forwarding": map[string]any{
				"srs": map[string]any{"active": "0123456789abcdef0123456789abcdef"},
				"arc": "arc-private-key", "dsn": "dsn-private-key",
			},
		},
	}}
	resolved, err := ResolveAcceptSecrets(context.Background(), provider, "smtp-mta", Accept{PlatformSigning: SMTPForwarding{
		ARC: SMTPForwardingARC{PrivateKeyRef: SecretRef{Path: "services/forwarding", Field: "arc"}},
		DSN: SMTPForwardingDSN{PrivateKeyRef: SecretRef{Path: "services/forwarding", Field: "dsn"}},
		SRS: HMACKeyRing{ActiveKID: "active", Keys: []HMACKey{{
			KID: "active", SecretRef: SecretRef{Path: "services/forwarding/srs", Field: "active"},
		}}},
	}})
	require.NoError(t, err)

	assert.Equal(t, "arc-private-key", resolved.PlatformSigning.ARC.PrivateKey)
	assert.Equal(t, "dsn-private-key", resolved.PlatformSigning.DSN.PrivateKey)
	assert.Equal(t, "0123456789abcdef0123456789abcdef", resolved.PlatformSigning.SRS.Keys[0].Secret)
}

func TestResolveAcceptSecretsReadsTheRelayGrantKeys(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"forwarding": map[string]any{"arc": "arc-private-key", "dsn": "dsn-private-key"},
			"grants":     map[string]any{"g1": "fedcba9876543210fedcba9876543210"},
		},
	}}
	resolved, err := ResolveAcceptSecrets(context.Background(), provider, "smtp-mta", Accept{
		PlatformSigning: SMTPForwarding{
			ARC: SMTPForwardingARC{PrivateKeyRef: SecretRef{Path: "services/forwarding", Field: "arc"}},
			DSN: SMTPForwardingDSN{PrivateKeyRef: SecretRef{Path: "services/forwarding", Field: "dsn"}},
		},
		RelayGrants: HMACKeyRing{ActiveKID: "g1", Keys: []HMACKey{{KID: "g1", SecretRef: SecretRef{Path: "services/grants", Field: "g1"}}}},
	})
	require.NoError(t, err)
	assert.Equal(t, "fedcba9876543210fedcba9876543210", resolved.RelayGrants.Keys[0].Secret)
}

func TestInlineRelayGrantKeysAreRejected(t *testing.T) {
	err := rejectInlineSecrets(App{Accept: Accept{RelayGrants: HMACKeyRing{Keys: []HMACKey{{KID: "g1", Secret: "inline"}}}}})
	assert.ErrorContains(t, err, "accept.relay_grants")
}

func TestInlinePlatformSigningKeysAreRejected(t *testing.T) {
	err := rejectInlineSecrets(App{Accept: Accept{PlatformSigning: SMTPForwarding{ARC: SMTPForwardingARC{PrivateKey: "inline"}}}})
	assert.ErrorContains(t, err, "accept.platform_signing.arc.private_key")
}
