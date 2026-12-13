// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"strings"
	"time"

	"corbie.sh/bus"
)

// NATS holds connection parameters for the NATS messaging layer.
// The URL is resolved from URLRef at service startup.
type NATS struct {
	URL            string    `koanf:"url"` // deprecated inline secret; rejected by Load.
	URLRef         SecretRef `koanf:"url_ref"`
	InboxPrefix    string    `koanf:"inbox_prefix"`
	Username       string    `koanf:"username"` // deprecated inline secret; rejected by Load.
	UsernameRef    SecretRef `koanf:"username_ref"`
	Password       string    `koanf:"password"` // deprecated inline secret; rejected by Load.
	PasswordRef    SecretRef `koanf:"password_ref"`
	CredsFile      string    `koanf:"creds_file"`
	TLSCAFile      string    `koanf:"tls_ca_file"`
	TLSServerName  string    `koanf:"tls_server_name"`
	ConnectTimeout int       `koanf:"connect_timeout_seconds"`
}

// ConnectionConfig maps application NATS settings to the messaging client. The
// environment selects the JetStream stream profile used for verification.
func (cfg NATS) ConnectionConfig(env string) bus.ConnectionConfig {
	return bus.ConnectionConfig{
		URL:           cfg.URL,
		Environment:   env,
		Timeout:       time.Duration(cfg.ConnectTimeout) * time.Second,
		CredsFile:     cfg.CredsFile,
		InboxPrefix:   cfg.InboxPrefix,
		TLSCAFile:     cfg.TLSCAFile,
		TLSServerName: cfg.TLSServerName,
		Username:      cfg.Username,
		Password:      cfg.Password,
	}
}

// NATSTier is the connection the stream owner uses to reach the client-facing NATS
// tier, which is a separate server in its own JetStream domain. Runtime services
// never connect to the tier: clients reach it over the websocket listener, and the
// control plane uses its own identity scoped to the notification stream.
//
// The block is optional. A deployment without a client tier leaves it zero and the
// stream owner then does not create the tier's mirror.
type NATSTier struct {
	URL            string    `koanf:"url"` // deprecated inline secret; rejected by Load.
	URLRef         SecretRef `koanf:"url_ref"`
	Username       string    `koanf:"username"` // deprecated inline secret; rejected by Load.
	UsernameRef    SecretRef `koanf:"username_ref"`
	Password       string    `koanf:"password"` // deprecated inline secret; rejected by Load.
	PasswordRef    SecretRef `koanf:"password_ref"`
	ConnectTimeout int       `koanf:"connect_timeout_seconds"`
	// OriginDomain is the hub's JetStream domain. Only the component that owns the
	// tier's mirror needs it: a mirror has to name its origin, so cmd/nats-bootstrap
	// requires it, while a consumer-only client of the same connection ignores it.
	OriginDomain string `koanf:"origin_domain"`
}

// Configured reports whether a client tier connection is configured at all.
func (cfg NATSTier) Configured() bool {
	return !cfg.URLRef.IsZero()
}

// ConnectionConfig maps the client tier settings to the messaging client. The tier
// carries no TLS here: its in-cluster client port is plaintext, and public clients
// terminate TLS at the ingress in front of the websocket listener.
func (cfg NATSTier) ConnectionConfig(env string) bus.ConnectionConfig {
	return bus.ConnectionConfig{
		URL:         cfg.URL,
		Environment: env,
		Timeout:     time.Duration(cfg.ConnectTimeout) * time.Second,
		Username:    cfg.Username,
		Password:    cfg.Password,
	}
}

// ResolveNATSSecrets fills NATS credentials from the secret provider,
// rejecting inline secrets that bypass Vault-backed resolution.
func ResolveNATSSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg NATS) (NATS, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if cfg.URLRef.IsZero() {
		return cfg, fmt.Errorf("nats.url_ref must be set")
	}
	url, err := provider.ReadSecret(ctx, cfg.URLRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("nats.url_ref: %w", err)
	}
	cfg.URL = url
	serviceName = strings.TrimSpace(serviceName)
	if strings.Contains(cfg.InboxPrefix, "{service}") && serviceName == "" {
		return cfg, fmt.Errorf("nats.inbox_prefix requires a service name")
	}
	cfg.InboxPrefix = strings.ReplaceAll(strings.TrimSpace(cfg.InboxPrefix), "{service}", serviceName)
	if cfg.UsernameRef.IsZero() != cfg.PasswordRef.IsZero() {
		return cfg, fmt.Errorf("nats.username_ref and nats.password_ref must both be set")
	}
	if !cfg.UsernameRef.IsZero() {
		username, err := provider.ReadSecret(ctx, cfg.UsernameRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("nats.username_ref: %w", err)
		}
		password, err := provider.ReadSecret(ctx, cfg.PasswordRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("nats.password_ref: %w", err)
		}
		cfg.Username = username
		cfg.Password = password
	}
	return cfg, nil
}

// ResolveNATSTierSecrets fills the client tier connection from the secret
// provider. The tier block is optional, so an unconfigured block is returned
// unchanged and the caller skips the tier entirely.
func ResolveNATSTierSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg NATSTier) (NATSTier, error) {
	if !cfg.Configured() {
		return cfg, nil
	}
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if cfg.UsernameRef.IsZero() != cfg.PasswordRef.IsZero() {
		return cfg, fmt.Errorf("nats_client_tier.username_ref and nats_client_tier.password_ref must both be set")
	}
	// Trimmed when set, because the mirror interpolates it into a subject. A
	// connection that only manages consumers leaves it empty.
	cfg.OriginDomain = strings.TrimSpace(cfg.OriginDomain)
	url, err := provider.ReadSecret(ctx, cfg.URLRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("nats_client_tier.url_ref: %w", err)
	}
	cfg.URL = url
	if !cfg.UsernameRef.IsZero() {
		username, err := provider.ReadSecret(ctx, cfg.UsernameRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("nats_client_tier.username_ref: %w", err)
		}
		password, err := provider.ReadSecret(ctx, cfg.PasswordRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("nats_client_tier.password_ref: %w", err)
		}
		cfg.Username = username
		cfg.Password = password
	}
	return cfg, nil
}
