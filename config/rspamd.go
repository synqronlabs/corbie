// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"strings"
)

// Rspamd holds the HTTP endpoints for spam and malware scanning.
// When disabled, the MTA listener skips verdict generation.
type Rspamd struct {
	Enabled               bool      `koanf:"enabled"`
	Addr                  string    `koanf:"addr"`
	ControllerAddr        string    `koanf:"controller_addr"`
	TimeoutSeconds        int       `koanf:"timeout_seconds"`
	TLSCAFile             string    `koanf:"tls_ca_file"`
	ControllerPassword    string    `koanf:"controller_password"` // inline secrets rejected by Load
	ControllerPasswordRef SecretRef `koanf:"controller_password_ref"`
}

// ResolveRspamd normalizes and validates the Rspamd client config.
func ResolveRspamd(cfg Rspamd) (Rspamd, error) {
	cfg.TLSCAFile = strings.TrimSpace(cfg.TLSCAFile)
	cfg.Addr = strings.TrimSpace(cfg.Addr)
	cfg.ControllerAddr = strings.TrimSpace(cfg.ControllerAddr)

	if cfg.Addr == "" {
		cfg.Addr = DefaultRspamdAddr
	}
	if cfg.ControllerAddr == "" {
		cfg.ControllerAddr = DefaultRspamdControllerAddr
	}
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = DefaultRspamdTimeoutSeconds
	}

	return cfg, nil
}

// ResolveRspamdSecrets resolves the controller credential for the learning worker.
func ResolveRspamdSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg Rspamd) (Rspamd, error) {
	if cfg.ControllerPasswordRef.IsZero() {
		return cfg, nil
	}
	if provider == nil {
		return cfg, fmt.Errorf("rspamd: secret provider is nil")
	}
	password, err := provider.ReadSecret(ctx, cfg.ControllerPasswordRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("rspamd.controller_password_ref: %w", err)
	}
	cfg.ControllerPassword = password
	return cfg, nil
}
