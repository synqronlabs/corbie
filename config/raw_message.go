// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
)

// RawMessage holds signed-URL settings for fetching stored raw messages.
type RawMessage struct {
	BaseURL         string `koanf:"base_url"`
	TokenIssuer     string `koanf:"token_issuer"`
	TokenAudience   string `koanf:"token_audience"`
	TokenTTLSeconds int    `koanf:"token_ttl_seconds"`
}

// RawMessageHTTP holds the static .eml HTTP service settings.
type RawMessageHTTP struct {
	Addr                   string      `koanf:"addr"`
	ReadTimeoutSeconds     int         `koanf:"read_timeout_seconds"`
	WriteTimeoutSeconds    int         `koanf:"write_timeout_seconds"`
	ShutdownTimeoutSeconds int         `koanf:"shutdown_timeout_seconds"`
	TokenIssuer            string      `koanf:"token_issuer"`
	TokenAudience          string      `koanf:"token_audience"`
	MaxPayloadBytes        int64       `koanf:"max_payload_bytes"`
	Signing                HMACKeyRing `koanf:"signing"`
}

// ResolveRawMessageHTTP fills unset raw-message HTTP fields with service
// defaults, validating explicit values.
func ResolveRawMessageHTTP(cfg RawMessageHTTP) (RawMessageHTTP, error) {
	return ResolveRawMessageHTTPForEnv("", cfg)
}

// ResolveRawMessageHTTPForEnv normalizes and validates the static raw-message HTTP service settings.
func ResolveRawMessageHTTPForEnv(env string, cfg RawMessageHTTP) (RawMessageHTTP, error) {
	cfg.Addr = strings.TrimSpace(cfg.Addr)
	cfg.TokenIssuer = strings.TrimSpace(cfg.TokenIssuer)
	cfg.TokenAudience = strings.TrimSpace(cfg.TokenAudience)
	cfg.Signing.ActiveKID = strings.TrimSpace(cfg.Signing.ActiveKID)
	for i := range cfg.Signing.Keys {
		cfg.Signing.Keys[i].KID = strings.TrimSpace(cfg.Signing.Keys[i].KID)
		cfg.Signing.Keys[i].Secret = strings.TrimSpace(cfg.Signing.Keys[i].Secret)
	}

	if cfg.Addr == "" {
		cfg.Addr = DefaultRawMessageAddr
	}
	if cfg.ReadTimeoutSeconds <= 0 {
		cfg.ReadTimeoutSeconds = DefaultRawMessageReadTimeout
	}
	if cfg.WriteTimeoutSeconds <= 0 {
		cfg.WriteTimeoutSeconds = DefaultRawMessageWriteTimeout
	}
	if cfg.ShutdownTimeoutSeconds <= 0 {
		cfg.ShutdownTimeoutSeconds = DefaultRawMessageShutdownTimeout
	}
	if cfg.TokenIssuer == "" {
		cfg.TokenIssuer = DefaultRawMessageTokenIssuer
	}
	if cfg.TokenAudience == "" {
		cfg.TokenAudience = DefaultRawMessageTokenAudience
	}
	if cfg.MaxPayloadBytes <= 0 {
		cfg.MaxPayloadBytes = DefaultRawMessageMaxPayloadBytes
	}
	if err := validateHMACSigning(env, "raw_message.signing", cfg.Signing); err != nil {
		return cfg, err
	}
	return cfg, nil
}
