// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"strings"
)

// ClickHouse holds connection parameters for analytics/evidence storage. The
// DSN is resolved from DSNRef at service startup.
type ClickHouse struct {
	DSN      string    `koanf:"dsn"` // deprecated inline secret; rejected by Load.
	DSNRef   SecretRef `koanf:"dsn_ref"`
	Database string    `koanf:"database"`
	// TLSCAFile is the CA bundle used to verify a secure ClickHouse endpoint.
	// The driver's DSN cannot carry a private CA, so a secure DSN whose server
	// certificate is not publicly trusted must name one here.
	TLSCAFile string `koanf:"tls_ca_file"`
}

// ResolveClickHouse normalizes non-secret ClickHouse settings.
func ResolveClickHouse(cfg ClickHouse) (ClickHouse, error) {
	cfg.Database = strings.TrimSpace(cfg.Database)
	if cfg.Database == "" {
		cfg.Database = DefaultClickHouseDatabase
	}
	cfg.TLSCAFile = strings.TrimSpace(cfg.TLSCAFile)
	return cfg, nil
}

// ResolveClickHouseSecrets fills ClickHouse credentials from the secret
// provider, rejecting inline secrets that bypass Vault-backed resolution.
func ResolveClickHouseSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg ClickHouse) (ClickHouse, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if cfg.DSNRef.IsZero() {
		return cfg, fmt.Errorf("clickhouse.dsn_ref must be set")
	}
	dsn, err := provider.ReadSecret(ctx, cfg.DSNRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("clickhouse.dsn_ref: %w", err)
	}
	cfg.DSN = dsn
	return cfg, nil
}
