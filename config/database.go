// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
)

// Database holds connection parameters for the primary database.
// The DSN is resolved from DSNRef at service startup.
type Database struct {
	DSN             string    `koanf:"dsn"` // deprecated inline secret; rejected by Load.
	DSNRef          SecretRef `koanf:"dsn_ref"`
	MaxOpenConns    int       `koanf:"max_open_conns"`
	MaxIdleConns    int       `koanf:"max_idle_conns"`
	ConnMaxLifetime int       `koanf:"conn_max_lifetime_seconds"`
}

// ResolveDatabaseSecrets fills database credentials from the secret
// provider, rejecting inline secrets that bypass Vault-backed resolution.
func ResolveDatabaseSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg Database) (Database, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if cfg.DSNRef.IsZero() {
		return cfg, fmt.Errorf("db.dsn_ref must be set")
	}
	dsn, err := provider.ReadSecret(ctx, cfg.DSNRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("db.dsn_ref: %w", err)
	}
	cfg.DSN = dsn
	return cfg, nil
}
