// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// ControlPlaneClientAddress says how the control plane finds the address a request came from,
// which keys its per-address rate limits.
type ControlPlaneClientAddress struct {
	// TrustedProxies are the CIDRs of the proxies in front of the control plane. X-Forwarded-For
	// is read only when the connection comes from one of them, and then the client is the rightmost
	// address that is not one of them. Empty ignores X-Forwarded-For.
	TrustedProxies []string `koanf:"trusted_proxies"`
	// DashboardKeyRef is the OpenBao secret holding the key, base64 encoded, that the dashboard
	// signs a browser's address with when it calls the control plane from its server. Unset ignores
	// the dashboard's address headers, so its calls are keyed by the dashboard's own address.
	DashboardKeyRef SecretRef `koanf:"dashboard_key_ref"`

	// Proxies is TrustedProxies parsed.
	Proxies []netip.Prefix `koanf:"-"`
	// DashboardKey is resolved from DashboardKeyRef and never read from configuration.
	DashboardKey []byte `koanf:"-"`
}

// DashboardKeyMinBytes is the shortest dashboard key accepted.
const DashboardKeyMinBytes = 32

// ResolveControlPlaneClientAddress parses the trusted proxies and resolves the dashboard key.
func ResolveControlPlaneClientAddress(ctx context.Context, provider SecretProvider, serviceName string, cfg ControlPlaneClientAddress) (ControlPlaneClientAddress, error) {
	cfg.Proxies = make([]netip.Prefix, 0, len(cfg.TrustedProxies))
	for _, raw := range cfg.TrustedProxies {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil {
			return cfg, fmt.Errorf("control_plane.client_address.trusted_proxies: %q is not a CIDR: %w", raw, err)
		}
		cfg.Proxies = append(cfg.Proxies, prefix.Masked())
	}
	if cfg.DashboardKeyRef.IsZero() {
		return cfg, nil
	}
	if provider == nil {
		return cfg, errors.New("config: secret provider is nil")
	}
	encoded, err := provider.ReadSecret(ctx, cfg.DashboardKeyRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("control_plane.client_address.dashboard_key_ref: %w", err)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return cfg, fmt.Errorf("control_plane.client_address.dashboard_key_ref must be standard base64: %w", err)
	}
	if len(key) < DashboardKeyMinBytes {
		return cfg, fmt.Errorf("control_plane.client_address.dashboard_key_ref must decode to at least %d bytes, not %d", DashboardKeyMinBytes, len(key))
	}
	cfg.DashboardKey = key
	return cfg, nil
}
