// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// MailNotify configures shared listener notification payload signing.
type MailNotify struct {
	RawMessageBaseURL string      `koanf:"raw_message_base_url"`
	TokenIssuer       string      `koanf:"token_issuer"`
	TokenAudience     string      `koanf:"token_audience"`
	TokenTTLSeconds   int         `koanf:"token_ttl_seconds"`
	Signing           HMACKeyRing `koanf:"signing"`
}

// ResolveMailNotify normalizes and validates shared notification signing settings.
func ResolveMailNotify(cfg MailNotify) (MailNotify, error) {
	cfg.RawMessageBaseURL = strings.TrimRight(strings.TrimSpace(cfg.RawMessageBaseURL), "/")
	cfg.TokenIssuer = strings.TrimSpace(cfg.TokenIssuer)
	cfg.TokenAudience = strings.TrimSpace(cfg.TokenAudience)
	cfg.Signing.ActiveKID = strings.TrimSpace(cfg.Signing.ActiveKID)
	if cfg.RawMessageBaseURL == "" {
		return cfg, fmt.Errorf("mail_notify.raw_message_base_url must not be empty")
	}
	parsedURL, err := url.ParseRequestURI(cfg.RawMessageBaseURL)
	if err != nil || parsedURL.Scheme != "https" || parsedURL.Host == "" {
		return cfg, fmt.Errorf("mail_notify.raw_message_base_url must be an absolute https URL")
	}
	if cfg.TokenIssuer == "" {
		cfg.TokenIssuer = DefaultMailNotifyTokenIssuer
	}
	if cfg.TokenAudience == "" {
		cfg.TokenAudience = DefaultRawMessageTokenAudience
	}
	if cfg.TokenTTLSeconds <= 0 {
		cfg.TokenTTLSeconds = DefaultMailNotifyTokenTTLSeconds
	} else if cfg.TokenTTLSeconds < DefaultMailNotifyTokenTTLSeconds {
		return cfg, fmt.Errorf("mail_notify.token_ttl_seconds must be at least 25 hours")
	}
	for i := range cfg.Signing.Keys {
		cfg.Signing.Keys[i].KID = strings.TrimSpace(cfg.Signing.Keys[i].KID)
		cfg.Signing.Keys[i].Secret = strings.TrimSpace(cfg.Signing.Keys[i].Secret)
	}
	if err := validateHMACSigning("", "mail_notify.signing", cfg.Signing); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// ResolveMailNotifySecrets resolves the notification signing ring from Vault.
func ResolveMailNotifySecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg MailNotify) (MailNotify, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	var err error
	cfg.Signing, err = ResolveHMACKeyRingSecrets(ctx, provider, serviceName, "mail_notify.signing", cfg.Signing)
	if err != nil {
		return cfg, err
	}
	return cfg, nil
}
