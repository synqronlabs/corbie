// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"encoding/base64"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func dashboardKeyProvider(encoded string) *LocalSecretProvider {
	return &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"controlplane": map[string]any{
				"client_address": map[string]any{"dashboard_key": encoded},
			},
		},
	}}
}

var dashboardKeyRef = SecretRef{Path: "services/{service}/client_address", Field: "dashboard_key"}

func TestResolveControlPlaneClientAddress(t *testing.T) {
	key := []byte(strings.Repeat("k", DashboardKeyMinBytes))
	resolved, err := ResolveControlPlaneClientAddress(context.Background(),
		dashboardKeyProvider(base64.StdEncoding.EncodeToString(key)), ControlPlaneServiceName,
		ControlPlaneClientAddress{TrustedProxies: []string{"10.244.1.7/16", " fd00::/8 "}, DashboardKeyRef: dashboardKeyRef})
	require.NoError(t, err)
	assert.Equal(t, []netip.Prefix{netip.MustParsePrefix("10.244.0.0/16"), netip.MustParsePrefix("fd00::/8")}, resolved.Proxies)
	assert.Equal(t, key, resolved.DashboardKey)
}

func TestResolveControlPlaneClientAddressNeedsNothing(t *testing.T) {
	resolved, err := ResolveControlPlaneClientAddress(context.Background(), nil, ControlPlaneServiceName, ControlPlaneClientAddress{})
	require.NoError(t, err)
	assert.Empty(t, resolved.Proxies)
	assert.Nil(t, resolved.DashboardKey)
}

func TestResolveControlPlaneClientAddressRefuses(t *testing.T) {
	_, err := ResolveControlPlaneClientAddress(context.Background(), nil, ControlPlaneServiceName,
		ControlPlaneClientAddress{TrustedProxies: []string{"10.0.0.1"}})
	require.ErrorContains(t, err, "is not a CIDR")

	short := base64.StdEncoding.EncodeToString([]byte("short"))
	_, err = ResolveControlPlaneClientAddress(context.Background(), dashboardKeyProvider(short), ControlPlaneServiceName,
		ControlPlaneClientAddress{DashboardKeyRef: dashboardKeyRef})
	require.ErrorContains(t, err, "at least 32 bytes")

	_, err = ResolveControlPlaneClientAddress(context.Background(), dashboardKeyProvider("not base64!"), ControlPlaneServiceName,
		ControlPlaneClientAddress{DashboardKeyRef: dashboardKeyRef})
	require.ErrorContains(t, err, "base64")
}
