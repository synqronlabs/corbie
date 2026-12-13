// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func connectedAppsFixture() ControlPlaneConnectedApps {
	return ControlPlaneConnectedApps{
		CryptoKeyRef: SecretRef{Path: "services/{service}/connected_apps", Field: "key"},
		CryptoKeyID:  "2026-11",
		DashboardURL: "https://app.example.test",
	}
}

func TestResolveControlPlaneConnectedApps(t *testing.T) {
	key := make([]byte, ConnectedAppsKeyBytes)
	for i := range key {
		key[i] = byte(i)
	}
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"controlplane": map[string]any{
				"connected_apps": map[string]any{"key": base64.StdEncoding.EncodeToString(key)},
			},
		},
	}}
	resolved, err := ResolveControlPlaneConnectedApps(context.Background(), provider, ControlPlaneServiceName, connectedAppsFixture())
	require.NoError(t, err)
	assert.Equal(t, key, resolved.CryptoKey)
	assert.Equal(t, "2026-11", resolved.CryptoKeyID)
}

func TestResolveControlPlaneConnectedAppsRejectsBadSettings(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"controlplane": map[string]any{
				"connected_apps": map[string]any{"key": "not-base64"},
			},
		},
	}}
	for _, testCase := range []struct {
		name    string
		mutate  func(*ControlPlaneConnectedApps)
		wantErr string
	}{
		{"no key id", func(c *ControlPlaneConnectedApps) { c.CryptoKeyID = "" }, "crypto_key_id"},
		{"no dashboard", func(c *ControlPlaneConnectedApps) { c.DashboardURL = "" }, "dashboard_url"},
		{"relative dashboard", func(c *ControlPlaneConnectedApps) { c.DashboardURL = "/app" }, "absolute"},
		{"no key ref", func(c *ControlPlaneConnectedApps) { c.CryptoKeyRef = SecretRef{} }, "crypto_key_ref"},
		{"bad base64", func(*ControlPlaneConnectedApps) {}, "base64"},
		{
			"wrong length",
			func(c *ControlPlaneConnectedApps) {
				c.CryptoKeyRef = SecretRef{Path: "services/{service}/connected_apps", Field: "short"}
			},
			"decode to 32 bytes",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			cfg := connectedAppsFixture()
			testCase.mutate(&cfg)
			testProvider := provider
			if testCase.name == "wrong length" {
				testProvider = &LocalSecretProvider{data: map[string]any{
					"services": map[string]any{
						"controlplane": map[string]any{
							"connected_apps": map[string]any{"short": base64.StdEncoding.EncodeToString([]byte("short"))},
						},
					},
				}}
			}
			_, err := ResolveControlPlaneConnectedApps(context.Background(), testProvider, ControlPlaneServiceName, cfg)
			require.ErrorContains(t, err, testCase.wantErr)
		})
	}
}
