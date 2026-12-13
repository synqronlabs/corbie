// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"strings"
)

// Etcd holds shared etcd client settings used by DNS projection and any future
// control-plane helpers that need strongly consistent shared state.
type Etcd struct {
	Endpoints          []string  `koanf:"endpoints"`
	Username           string    `koanf:"username"`
	Password           string    `koanf:"password"` // deprecated inline secret; rejected by Load.
	PasswordRef        SecretRef `koanf:"password_ref"`
	DialTimeoutSeconds int       `koanf:"dial_timeout_seconds"`
	DNSPathPrefix      string    `koanf:"dns_path_prefix"`
	TLSCAFile          string    `koanf:"tls_ca_file"`
	TLSCertFile        string    `koanf:"tls_cert_file"`
	TLSKeyFile         string    `koanf:"tls_key_file"`
}

// ResolveEtcd normalizes and validates etcd client settings.
func ResolveEtcd(cfg Etcd) (Etcd, error) {
	endpoints := make([]string, 0, len(cfg.Endpoints))
	for _, endpoint := range cfg.Endpoints {
		endpoint = strings.TrimSpace(endpoint)
		if endpoint != "" {
			endpoints = append(endpoints, endpoint)
		}
	}
	if len(endpoints) == 0 {
		return cfg, fmt.Errorf("etcd.endpoints must not be empty")
	}

	cfg.Endpoints = endpoints
	cfg.Username = strings.TrimSpace(cfg.Username)
	cfg.Password = strings.TrimSpace(cfg.Password)
	cfg.DNSPathPrefix = strings.TrimSpace(cfg.DNSPathPrefix)
	if cfg.DNSPathPrefix == "" {
		cfg.DNSPathPrefix = "/skydns"
	}
	if !strings.HasPrefix(cfg.DNSPathPrefix, "/") {
		cfg.DNSPathPrefix = "/" + cfg.DNSPathPrefix
	}
	cfg.DNSPathPrefix = strings.TrimRight(cfg.DNSPathPrefix, "/")
	if cfg.DNSPathPrefix == "" {
		cfg.DNSPathPrefix = "/skydns"
	}

	if cfg.DialTimeoutSeconds <= 0 {
		cfg.DialTimeoutSeconds = 5
	}

	cfg.TLSCAFile = strings.TrimSpace(cfg.TLSCAFile)
	cfg.TLSCertFile = strings.TrimSpace(cfg.TLSCertFile)
	cfg.TLSKeyFile = strings.TrimSpace(cfg.TLSKeyFile)
	if (cfg.TLSCertFile == "") != (cfg.TLSKeyFile == "") {
		return cfg, fmt.Errorf("etcd.tls_cert_file and etcd.tls_key_file must both be set")
	}

	return cfg, nil
}

// ResolveEtcdSecrets fills etcd credentials from the secret provider,
// rejecting inline secrets that bypass Vault-backed resolution.
func ResolveEtcdSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg Etcd) (Etcd, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if !cfg.PasswordRef.IsZero() {
		password, err := provider.ReadSecret(ctx, cfg.PasswordRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("etcd.password_ref: %w", err)
		}
		cfg.Password = password
	}
	return cfg, nil
}
