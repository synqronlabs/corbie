// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// ControlPlaneConnectedApps configures the device-flow server for connected
// apps (docs/concepts/identity/connected-applications.md).
type ControlPlaneConnectedApps struct {
	// CryptoKeyRef is the OpenBao secret holding the 32-byte AES-256-GCM key that
	// encrypts app access tokens, base64 encoded. Rotating it ends every
	// outstanding access token; apps renew with their refresh tokens.
	CryptoKeyRef SecretRef `koanf:"crypto_key_ref"`
	// CryptoKeyID names the current key, so a rotation is visible in tokens.
	CryptoKeyID string `koanf:"crypto_key_id"`
	// DashboardURL is the dashboard base where a user enters a device code.
	DashboardURL string `koanf:"dashboard_url"`
	// CryptoKey is resolved from CryptoKeyRef and never read from configuration.
	CryptoKey []byte `koanf:"-"`
}

// ConnectedAppsKeyBytes is the key length AES-256-GCM requires.
const ConnectedAppsKeyBytes = 32

// ResolveControlPlaneConnectedApps validates the section and resolves the token
// key. Only the control plane serves the device flow, so only it calls this.
func ResolveControlPlaneConnectedApps(ctx context.Context, provider SecretProvider, serviceName string, cfg ControlPlaneConnectedApps) (ControlPlaneConnectedApps, error) {
	if provider == nil {
		return cfg, errors.New("config: secret provider is nil")
	}
	cfg.CryptoKeyID = strings.TrimSpace(cfg.CryptoKeyID)
	if cfg.CryptoKeyID == "" {
		return cfg, errors.New("control_plane.connected_apps.crypto_key_id must not be empty")
	}
	if strings.TrimSpace(cfg.DashboardURL) == "" {
		return cfg, errors.New("control_plane.connected_apps.dashboard_url must not be empty")
	}
	parsed, err := url.Parse(strings.TrimSpace(cfg.DashboardURL))
	if err != nil || !parsed.IsAbs() || parsed.Host == "" {
		return cfg, errors.New("control_plane.connected_apps.dashboard_url must be an absolute URL")
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return cfg, errors.New("control_plane.connected_apps.dashboard_url must use http or https")
	}
	if cfg.CryptoKeyRef.IsZero() {
		return cfg, errors.New("control_plane.connected_apps.crypto_key_ref must be set")
	}
	encoded, err := provider.ReadSecret(ctx, cfg.CryptoKeyRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("control_plane.connected_apps.crypto_key_ref: %w", err)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return cfg, fmt.Errorf("control_plane.connected_apps.crypto_key_ref must be standard base64: %w", err)
	}
	if len(key) != ConnectedAppsKeyBytes {
		return cfg, fmt.Errorf("control_plane.connected_apps.crypto_key_ref must decode to %d bytes, not %d", ConnectedAppsKeyBytes, len(key))
	}
	cfg.CryptoKey = key
	return cfg, nil
}
