// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"strings"
)

// NATSAuthCallout configures the client notification authorization callout that
// admits credential-authenticated clients to the client-facing NATS tier.
type NATSAuthCallout struct {
	// Account is the client-facing account name a minted user JWT targets.
	Account string      `koanf:"account"`
	Probes  ProbeServer `koanf:"probes"`
	// JWTLifetimeSeconds bounds how long an admitted connection may live before
	// the server ends it; it is the upper bound on revocation latency for an
	// established connection.
	JWTLifetimeSeconds int `koanf:"jwt_lifetime_seconds"`
	// CacheTTLSeconds bounds how long a successful verification is reused. It
	// must not exceed the JWT lifetime, or a revoked key could be re-admitted
	// after its replacement connection would already have expired.
	CacheTTLSeconds int `koanf:"cache_ttl_seconds"`
	CacheEntries    int `koanf:"cache_entries"`
	// IssuerSeedRef points at the account nkey seed that signs user and response
	// JWTs; XKeySeedRef points at the curve seed that seals the callout wire.
	IssuerSeedRef SecretRef `koanf:"issuer_seed_ref"`
	XKeySeedRef   SecretRef `koanf:"xkey_seed_ref"`
	// IssuerSeed and XKeySeed hold the resolved signing and sealing seeds. They
	// are populated from IssuerSeedRef and XKeySeedRef at startup and are never
	// set in configuration.
	IssuerSeed string                    `koanf:"issuer_seed"`
	XKeySeed   string                    `koanf:"xkey_seed"`
	FailedAuth NATSAuthCalloutFailedAuth `koanf:"failed_auth"`
	Valkey     NATSAuthCalloutValkey     `koanf:"valkey"`
	// Hub is the hub's callout for edge agents, which this service also runs when enabled.
	Hub NATSAuthCalloutHub `koanf:"hub"`
}

// NATSAuthCalloutFailedAuth bounds failed client authentications. The platform
// defaults mirror the submission source-abuse values so the two surfaces behave
// consistently, but this is the callout's own policy: the budget is keyed by API
// key prefix, not by client address.
type NATSAuthCalloutFailedAuth struct {
	RatePerMinute  float64 `koanf:"rate_per_minute"`
	Burst          int     `koanf:"burst"`
	LockoutSeconds int     `koanf:"lockout_seconds"`
}

// NATSAuthCalloutValkey holds the failure budget backend. It may point at the
// same Valkey instance the submission service uses, but its key namespace is its
// own: the budget is keyed by credential username rather than by client address.
type NATSAuthCalloutValkey struct {
	Addresses             []string  `koanf:"addresses"`
	Username              string    `koanf:"username"`
	Password              string    `koanf:"password"` // deprecated inline secret; rejected by Load.
	PasswordRef           SecretRef `koanf:"password_ref"`
	DB                    int       `koanf:"db"`
	KeyPrefix             string    `koanf:"key_prefix"`
	HashTag               string    `koanf:"hash_tag"`
	ConnectTimeoutSeconds int       `koanf:"connect_timeout_seconds"`
	// TLSCAFile names the CA that signs the Valkey server certificate. Empty
	// leaves the connection plaintext for the development and staging listeners.
	TLSCAFile string `koanf:"tls_ca_file"`
	// TLSServerName overrides the verified name when it differs from the dialed
	// address.
	TLSServerName string `koanf:"tls_server_name"`
}

// ResolveNATSAuthCallout fills unset client notification callout fields with
// defaults and validates the values that bound revocation latency.
func ResolveNATSAuthCallout(cfg NATSAuthCallout) (NATSAuthCallout, error) {
	cfg, err := resolveNATSAuthCalloutTokens(cfg)
	if err != nil {
		return cfg, err
	}
	cfg.FailedAuth, err = resolveNATSAuthCalloutFailedAuth(cfg.FailedAuth)
	if err != nil {
		return cfg, err
	}
	cfg.Valkey = applyNATSAuthCalloutValkeyDefaults(cfg.Valkey)
	cfg.Hub, err = resolveNATSAuthCalloutHub(cfg.Hub)
	return cfg, err
}

// resolveNATSAuthCalloutTokens fills and validates the account, the issued JWT's lifetime, the
// decision cache, and the seed references.
func resolveNATSAuthCalloutTokens(cfg NATSAuthCallout) (NATSAuthCallout, error) {
	cfg.Account = strings.TrimSpace(cfg.Account)
	if cfg.Account == "" {
		cfg.Account = DefaultNATSAuthCalloutAccount
	}
	if cfg.JWTLifetimeSeconds < 0 {
		return cfg, fmt.Errorf("nats_auth_callout.jwt_lifetime_seconds must be non-negative")
	}
	if cfg.JWTLifetimeSeconds == 0 {
		cfg.JWTLifetimeSeconds = DefaultNATSAuthCalloutJWTLifetimeSeconds
	}
	if cfg.CacheTTLSeconds < 0 {
		return cfg, fmt.Errorf("nats_auth_callout.cache_ttl_seconds must be non-negative")
	}
	if cfg.CacheTTLSeconds == 0 {
		cfg.CacheTTLSeconds = DefaultNATSAuthCalloutCacheTTLSeconds
	}
	if cfg.CacheTTLSeconds > cfg.JWTLifetimeSeconds {
		return cfg, fmt.Errorf("nats_auth_callout.cache_ttl_seconds must not exceed nats_auth_callout.jwt_lifetime_seconds")
	}
	if cfg.CacheEntries < 0 {
		return cfg, fmt.Errorf("nats_auth_callout.cache_entries must be non-negative")
	}
	if cfg.CacheEntries == 0 {
		cfg.CacheEntries = DefaultNATSAuthCalloutCacheEntries
	}
	if cfg.IssuerSeedRef.IsZero() {
		return cfg, fmt.Errorf("nats_auth_callout.issuer_seed_ref must be set")
	}
	if cfg.XKeySeedRef.IsZero() {
		return cfg, fmt.Errorf("nats_auth_callout.xkey_seed_ref must be set")
	}
	return cfg, nil
}

// resolveNATSAuthCalloutFailedAuth fills and validates the failed-authentication limiter, whose
// defaults are submission's.
func resolveNATSAuthCalloutFailedAuth(cfg NATSAuthCalloutFailedAuth) (NATSAuthCalloutFailedAuth, error) {
	if cfg.RatePerMinute < 0 {
		return cfg, fmt.Errorf("nats_auth_callout.failed_auth.rate_per_minute must be non-negative")
	}
	if cfg.RatePerMinute == 0 {
		cfg.RatePerMinute = DefaultSMTPSubmissionFailedAuthRate
	}
	if cfg.Burst < 0 {
		return cfg, fmt.Errorf("nats_auth_callout.failed_auth.burst must be non-negative")
	}
	if cfg.Burst == 0 {
		cfg.Burst = DefaultSMTPSubmissionFailedAuthBurst
	}
	if cfg.LockoutSeconds < 0 {
		return cfg, fmt.Errorf("nats_auth_callout.failed_auth.lockout_seconds must be non-negative")
	}
	if cfg.LockoutSeconds == 0 {
		cfg.LockoutSeconds = DefaultSMTPSubmissionAuthLockoutSeconds
	}
	return cfg, nil
}

// applyNATSAuthCalloutValkeyDefaults fills the limiter's Valkey settings left unset.
func applyNATSAuthCalloutValkeyDefaults(cfg NATSAuthCalloutValkey) NATSAuthCalloutValkey {
	if len(cfg.Addresses) == 0 {
		cfg.Addresses = []string{DefaultSMTPSubmissionSourceAbuseValkeyAddress}
	}
	if strings.TrimSpace(cfg.KeyPrefix) == "" {
		cfg.KeyPrefix = DefaultNATSAuthCalloutValkeyKeyPrefix
	}
	if strings.TrimSpace(cfg.HashTag) == "" {
		cfg.HashTag = DefaultNATSAuthCalloutValkeyHashTag
	}
	if cfg.ConnectTimeoutSeconds == 0 {
		cfg.ConnectTimeoutSeconds = DefaultSMTPSubmissionSourceAbuseValkeyConnect
	}
	return cfg
}

// ResolveNATSAuthCalloutSecrets resolves the signing seed, the sealing seed, and
// the shared budget password through the runtime secret provider.
func ResolveNATSAuthCalloutSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg NATSAuthCallout) (NATSAuthCallout, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	issuerSeed, err := provider.ReadSecret(ctx, cfg.IssuerSeedRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("nats_auth_callout.issuer_seed_ref: %w", err)
	}
	xkeySeed, err := provider.ReadSecret(ctx, cfg.XKeySeedRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("nats_auth_callout.xkey_seed_ref: %w", err)
	}
	cfg.IssuerSeed = issuerSeed
	cfg.XKeySeed = xkeySeed

	if !cfg.Valkey.PasswordRef.IsZero() {
		password, err := provider.ReadSecret(ctx, cfg.Valkey.PasswordRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("nats_auth_callout.valkey.password_ref: %w", err)
		}
		cfg.Valkey.Password = password
	}
	hub, err := resolveNATSAuthCalloutHubSecrets(ctx, provider, serviceName, cfg.Hub)
	cfg.Hub = hub
	return cfg, err
}
