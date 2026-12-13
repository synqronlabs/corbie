// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"strings"
)

// HMACKeyRing holds the active key ID plus all verification keys for
// webhook and token signing. Secrets resolve from Vault at load time.
type HMACKeyRing struct {
	ActiveKID string    `koanf:"active_kid"`
	Keys      []HMACKey `koanf:"keys"`
}

// HMACKey is one signing key in a ring: its ID plus a Vault reference.
// Inline secrets are deprecated and rejected at load.
type HMACKey struct {
	KID       string    `koanf:"kid"`
	Secret    string    `koanf:"secret"` // deprecated inline secret; rejected by Load.
	SecretRef SecretRef `koanf:"secret_ref"`
}

func validateHMACSigning(env, label string, ring HMACKeyRing) error {
	if ring.ActiveKID == "" {
		return fmt.Errorf("%s.active_kid must not be empty", label)
	}
	if len(ring.Keys) == 0 {
		return fmt.Errorf("%s.keys must not be empty", label)
	}
	seen := make(map[string]struct{}, len(ring.Keys))
	activeFound := false
	for i, key := range ring.Keys {
		if key.KID == "" {
			return fmt.Errorf("%s.keys[%d].kid must not be empty", label, i)
		}
		if _, ok := seen[key.KID]; ok {
			return fmt.Errorf("%s.keys[%d].kid %q is duplicated", label, i, key.KID)
		}
		seen[key.KID] = struct{}{}
		if len(key.Secret) < 32 {
			return fmt.Errorf("%s.keys[%d].secret must be at least 32 characters", label, i)
		}
		if strings.EqualFold(strings.TrimSpace(env), "production") && isDevelopmentWebhookSecret(key.Secret) {
			return fmt.Errorf("%s.keys[%d].secret must not use a development placeholder in production", label, i)
		}
		if key.KID == ring.ActiveKID {
			activeFound = true
		}
	}
	if !activeFound {
		return fmt.Errorf("%s.active_kid %q does not match any configured key", label, ring.ActiveKID)
	}
	return nil
}

func isDevelopmentWebhookSecret(secret string) bool {
	normalized := strings.ToLower(strings.TrimSpace(secret))
	return strings.Contains(normalized, "change-me") ||
		strings.Contains(normalized, "local-dev") ||
		strings.Contains(normalized, "development")
}

// ResolveHMACKeyRingSecrets fills every key's secret in an HMAC ring from
// the provider, keeping the active key ID for signing and the rest for
// verification during rotation.
func ResolveHMACKeyRingSecrets(ctx context.Context, provider SecretProvider, serviceName, label string, ring HMACKeyRing) (HMACKeyRing, error) {
	if provider == nil {
		return ring, fmt.Errorf("config: secret provider is nil")
	}
	for i := range ring.Keys {
		if ring.Keys[i].SecretRef.IsZero() {
			return ring, fmt.Errorf("%s.keys[%d].secret_ref must be set", label, i)
		}
		secret, err := provider.ReadSecret(ctx, ring.Keys[i].SecretRef, serviceName)
		if err != nil {
			return ring, fmt.Errorf("%s.keys[%d].secret_ref: %w", label, i, err)
		}
		ring.Keys[i].Secret = secret
	}
	return ring, nil
}
