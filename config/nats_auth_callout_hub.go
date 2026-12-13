// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"strings"
)

// NATSAuthCalloutHub configures the hub's authorization callout, which admits edge agents to the
// bus account (core/docs/design/delivery.md, "Edge agents"). It runs in the same service as the
// client-tier callout but has its own connection, because the service's nats section points at the
// client tier, and its own keys. It is off unless enabled.
type NATSAuthCalloutHub struct {
	Enabled bool `koanf:"enabled"`
	// Account is the bus account an admitted agent joins.
	Account string `koanf:"account"`
	// JWTLifetimeSeconds bounds how long an agent connection lives before it authenticates again,
	// and so how long a revoked agent keeps a connection it already has.
	JWTLifetimeSeconds int `koanf:"jwt_lifetime_seconds"`
	// IssuerSeedRef and XKeySeedRef point at the hub callout's signing and sealing seeds.
	IssuerSeedRef SecretRef `koanf:"issuer_seed_ref"`
	XKeySeedRef   SecretRef `koanf:"xkey_seed_ref"`
	// The hub connection, as the callout's auth user. TLSCAFile and TLSServerName verify the
	// internal cluster's certificate.
	URL           string    `koanf:"url"`
	Username      string    `koanf:"username"`
	PasswordRef   SecretRef `koanf:"password_ref"`
	TLSCAFile     string    `koanf:"tls_ca_file"`
	TLSServerName string    `koanf:"tls_server_name"`
	// IssuerSeed, XKeySeed, and Password are resolved from their references at startup and are
	// never set in configuration.
	IssuerSeed string `koanf:"issuer_seed"`
	XKeySeed   string `koanf:"xkey_seed"`
	Password   string `koanf:"password"`
}

// resolveNATSAuthCalloutHub fills the hub callout's defaults and checks what it needs to run.
func resolveNATSAuthCalloutHub(cfg NATSAuthCalloutHub) (NATSAuthCalloutHub, error) {
	if !cfg.Enabled {
		return cfg, nil
	}
	cfg.Account = strings.TrimSpace(cfg.Account)
	if cfg.Account == "" {
		cfg.Account = DefaultNATSAuthCalloutHubAccount
	}
	if cfg.JWTLifetimeSeconds < 0 {
		return cfg, fmt.Errorf("nats_auth_callout.hub.jwt_lifetime_seconds must be non-negative")
	}
	if cfg.JWTLifetimeSeconds == 0 {
		cfg.JWTLifetimeSeconds = DefaultNATSAuthCalloutHubJWTLifetimeSeconds
	}
	cfg.URL = strings.TrimSpace(cfg.URL)
	switch {
	case cfg.URL == "":
		return cfg, fmt.Errorf("nats_auth_callout.hub.url must be set")
	case strings.TrimSpace(cfg.Username) == "" || cfg.PasswordRef.IsZero():
		return cfg, fmt.Errorf("nats_auth_callout.hub.username and password_ref must be set")
	case cfg.IssuerSeedRef.IsZero():
		return cfg, fmt.Errorf("nats_auth_callout.hub.issuer_seed_ref must be set")
	case cfg.XKeySeedRef.IsZero():
		return cfg, fmt.Errorf("nats_auth_callout.hub.xkey_seed_ref must be set")
	}
	return cfg, nil
}

// resolveNATSAuthCalloutHubSecrets reads the hub callout's seeds and password when it is enabled.
func resolveNATSAuthCalloutHubSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg NATSAuthCalloutHub) (NATSAuthCalloutHub, error) {
	if !cfg.Enabled {
		return cfg, nil
	}
	var err error
	if cfg.IssuerSeed, err = provider.ReadSecret(ctx, cfg.IssuerSeedRef, serviceName); err != nil {
		return cfg, fmt.Errorf("nats_auth_callout.hub.issuer_seed_ref: %w", err)
	}
	if cfg.XKeySeed, err = provider.ReadSecret(ctx, cfg.XKeySeedRef, serviceName); err != nil {
		return cfg, fmt.Errorf("nats_auth_callout.hub.xkey_seed_ref: %w", err)
	}
	if cfg.Password, err = provider.ReadSecret(ctx, cfg.PasswordRef, serviceName); err != nil {
		return cfg, fmt.Errorf("nats_auth_callout.hub.password_ref: %w", err)
	}
	return cfg, nil
}
