// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func hubCallout() NATSAuthCallout {
	return NATSAuthCallout{
		IssuerSeedRef: SecretRef{Path: "services/{service}/keys", Field: "issuer_seed"},
		XKeySeedRef:   SecretRef{Path: "services/{service}/keys", Field: "xkey_seed"},
		Hub: NATSAuthCalloutHub{
			Enabled:       true,
			URL:           "tls://nats.internal:4222",
			Username:      "callout",
			PasswordRef:   SecretRef{Path: "services/{service}/hub", Field: "password"},
			IssuerSeedRef: SecretRef{Path: "services/{service}/hub", Field: "issuer_seed"},
			XKeySeedRef:   SecretRef{Path: "services/{service}/hub", Field: "xkey_seed"},
		},
	}
}

func TestResolveNATSAuthCalloutHubIsOffUnlessEnabled(t *testing.T) {
	cfg := hubCallout()
	cfg.Hub = NATSAuthCalloutHub{}
	resolved, err := ResolveNATSAuthCallout(cfg)
	require.NoError(t, err, "a disabled hub callout needs nothing")
	assert.False(t, resolved.Hub.Enabled)
}

func TestResolveNATSAuthCalloutHubDefaults(t *testing.T) {
	resolved, err := ResolveNATSAuthCallout(hubCallout())
	require.NoError(t, err)
	assert.Equal(t, DefaultNATSAuthCalloutHubAccount, resolved.Hub.Account)
	assert.Equal(t, DefaultNATSAuthCalloutHubJWTLifetimeSeconds, resolved.Hub.JWTLifetimeSeconds)
}

func TestResolveNATSAuthCalloutHubRequiresItsConnectionAndKeys(t *testing.T) {
	for name, unset := range map[string]func(*NATSAuthCalloutHub){
		"url":             func(h *NATSAuthCalloutHub) { h.URL = "" },
		"password_ref":    func(h *NATSAuthCalloutHub) { h.PasswordRef = SecretRef{} },
		"issuer_seed_ref": func(h *NATSAuthCalloutHub) { h.IssuerSeedRef = SecretRef{} },
		"xkey_seed_ref":   func(h *NATSAuthCalloutHub) { h.XKeySeedRef = SecretRef{} },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := hubCallout()
			unset(&cfg.Hub)
			_, err := ResolveNATSAuthCallout(cfg)
			require.ErrorContains(t, err, name)
		})
	}
}

type hubSecrets map[string]string

func (s hubSecrets) ReadSecret(_ context.Context, ref SecretRef, _ string) (string, error) {
	return s[ref.Path+"#"+ref.Field], nil
}

func (s hubSecrets) ReadSecretData(context.Context, string, string) (map[string]any, error) {
	return nil, nil
}

func TestResolveNATSAuthCalloutHubSecrets(t *testing.T) {
	cfg, err := ResolveNATSAuthCallout(hubCallout())
	require.NoError(t, err)
	resolved, err := ResolveNATSAuthCalloutSecrets(context.Background(), hubSecrets{
		"services/{service}/hub#password":    "hub-password",
		"services/{service}/hub#issuer_seed": "hub-issuer",
		"services/{service}/hub#xkey_seed":   "hub-xkey",
	}, "natscallout", cfg)
	require.NoError(t, err)
	assert.Equal(t, "hub-password", resolved.Hub.Password)
	assert.Equal(t, "hub-issuer", resolved.Hub.IssuerSeed)
	assert.Equal(t, "hub-xkey", resolved.Hub.XKeySeed)
}
