// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
)

// SMTPSubmission holds the bootstrap listener settings for the submission edge.
// Credentials can come from Vault or config.local.yaml; the TLS certificate is
// loaded separately from Vault at runtime.
type SMTPSubmission struct {
	Domain             string                           `koanf:"domain"`
	Addr               string                           `koanf:"addr"`
	Probes             ProbeServer                      `koanf:"probes"`
	Auth               SMTPSubmissionAuth               `koanf:"auth"`
	TLS                SMTPSubmissionTLS                `koanf:"tls"`
	SourceAbuse        SMTPSubmissionSourceAbuse        `koanf:"source_abuse"`
	ReputationThrottle SMTPSubmissionReputationThrottle `koanf:"reputation_throttle"`
	HeaderFixups       SMTPSubmissionHeaderFixups       `koanf:"header_fixups"`
	ProxyProtocol      SMTPSubmissionProxyProtocol      `koanf:"proxy_protocol"`
}

// SMTPSubmissionProxyProtocol turns on the PROXY protocol (v1 and v2) for the public submission
// listeners, SMTP and HTTPS, behind a proxy that passes TLS through. When TrustedProxies is set, a
// connection must come from one of them and open with a PROXY header, whose source address is then
// the client's address everywhere: source admission, lockouts, the Received header, logs, and
// telemetry. Any other connection is closed. Empty leaves the listeners as they are.
type SMTPSubmissionProxyProtocol struct {
	// TrustedProxies are the CIDRs of the proxies in front of the listeners.
	TrustedProxies []string `koanf:"trusted_proxies"`

	// Proxies is TrustedProxies parsed.
	Proxies []netip.Prefix `koanf:"-"`
}

// SMTPSubmissionAuth is kept for backward compatibility with legacy local
// config files. The submission listener now authenticates callers against the
// database, so these fields are ignored.
type SMTPSubmissionAuth struct {
	Username     string `koanf:"username"`
	Password     string `koanf:"password"`
	PasswordHash string `koanf:"password_hash"`
}

// SMTPSubmissionTLS identifies the Vault secret that stores the STARTTLS
// certificate material for the submission listener.
type SMTPSubmissionTLS struct {
	SecretPath             string `koanf:"secret_path"`
	RefreshIntervalSeconds int    `koanf:"refresh_interval_seconds"`
}

// SMTPSubmissionHeaderFixups controls repair of non-compliant RFC 5322 headers
// from submission clients that do not produce strictly compliant mail, such as
// a Return-Path emitted after regular headers and without angle brackets.
// Repair rewrites the header block, which can invalidate a client DKIM or ARC
// signature; it defaults to true when loaded through app config, and
// enabled: false restores strict validation.
type SMTPSubmissionHeaderFixups struct {
	Enabled bool `koanf:"enabled"`
}

// SMTPSubmissionSourceAbuse controls unauthenticated source-IP admission and
// failed-authentication lockouts at the public submission edge.
type SMTPSubmissionSourceAbuse struct {
	Enabled                 bool                            `koanf:"enabled"`
	Backend                 string                          `koanf:"backend"`
	Valkey                  SMTPSubmissionSourceAbuseValkey `koanf:"valkey"`
	SessionRatePerMinute    float64                         `koanf:"session_rate_per_minute"`
	SessionBurst            int                             `koanf:"session_burst"`
	MaxConcurrentSessions   int                             `koanf:"max_concurrent_sessions"`
	FailedAuthRatePerMinute float64                         `koanf:"failed_auth_rate_per_minute"`
	FailedAuthBurst         int                             `koanf:"failed_auth_burst"`
	AuthLockoutSeconds      int                             `koanf:"auth_lockout_seconds"`
	ReservationTTLSeconds   int                             `koanf:"reservation_ttl_seconds"`
}

// SMTPSubmissionSourceAbuseValkey holds Valkey connection settings for
// distributed source-IP abuse controls.
type SMTPSubmissionSourceAbuseValkey struct {
	Addresses             []string  `koanf:"addresses"`
	Username              string    `koanf:"username"`
	Password              string    `koanf:"password"` // deprecated inline secret; rejected by Load.
	PasswordRef           SecretRef `koanf:"password_ref"`
	DB                    int       `koanf:"db"`
	KeyPrefix             string    `koanf:"key_prefix"`
	ConnectTimeoutSeconds int       `koanf:"connect_timeout_seconds"`
	// TLSCAFile names the CA that signs the Valkey server certificate. Empty
	// leaves the connection plaintext for the development and staging listeners.
	TLSCAFile string `koanf:"tls_ca_file"`
	// TLSServerName overrides the verified name when it differs from the dialed
	// address.
	TLSServerName string `koanf:"tls_server_name"`
}

// SMTPSubmissionReputationThrottle controls tenant submission admission based
// on the current reputation score materialized by smtp-feedback.
type SMTPSubmissionReputationThrottle struct {
	Enabled               bool                                   `koanf:"enabled"`
	Backend               string                                 `koanf:"backend"`
	Valkey                SMTPSubmissionReputationThrottleValkey `koanf:"valkey"`
	ReservationTTLSeconds int                                    `koanf:"reservation_ttl_seconds"`
}

// SMTPSubmissionReputationThrottleValkey holds Valkey connection settings used
// when distributed submission throttling is enabled.
type SMTPSubmissionReputationThrottleValkey struct {
	Addresses             []string  `koanf:"addresses"`
	Username              string    `koanf:"username"`
	Password              string    `koanf:"password"` // deprecated inline secret; rejected by Load.
	PasswordRef           SecretRef `koanf:"password_ref"`
	DB                    int       `koanf:"db"`
	KeyPrefix             string    `koanf:"key_prefix"`
	ConnectTimeoutSeconds int       `koanf:"connect_timeout_seconds"`
	// TLSCAFile names the CA that signs the Valkey server certificate. Empty
	// leaves the connection plaintext for the development and staging listeners.
	TLSCAFile string `koanf:"tls_ca_file"`
	// TLSServerName overrides the verified name when it differs from the dialed
	// address.
	TLSServerName string `koanf:"tls_server_name"`
}

// ResolveSMTPSubmission normalizes and validates the smtp-submission listener
// config. It is intentionally opt-in because other services also load App and
// should not be forced to provide submission-specific settings.
func ResolveSMTPSubmission(cfg SMTPSubmission) (SMTPSubmission, error) {
	cfg.Domain = strings.TrimSpace(cfg.Domain)
	cfg.Addr = strings.TrimSpace(cfg.Addr)
	cfg.Probes.Addr = strings.TrimSpace(cfg.Probes.Addr)
	cfg.TLS.SecretPath = strings.TrimSpace(cfg.TLS.SecretPath)

	if cfg.Domain == "" {
		return cfg, fmt.Errorf("smtp_submission.domain must not be empty")
	}
	if cfg.Addr == "" {
		cfg.Addr = DefaultSMTPSubmissionAddr
	}
	if cfg.Probes.Addr == "" {
		cfg.Probes.Addr = DefaultSMTPSubmissionProbeAddr
	}
	if cfg.TLS.SecretPath == "" {
		cfg.TLS.SecretPath = DefaultSMTPSubmissionTLSSecretPath
	}
	if cfg.TLS.RefreshIntervalSeconds < 0 {
		return cfg, fmt.Errorf("smtp_submission.tls.refresh_interval_seconds must be non-negative")
	}
	if cfg.TLS.RefreshIntervalSeconds == 0 {
		cfg.TLS.RefreshIntervalSeconds = DefaultSMTPTLSRefreshIntervalSeconds
	}
	sourceAbuse, err := ResolveSMTPSubmissionSourceAbuse(cfg.SourceAbuse)
	if err != nil {
		return cfg, err
	}
	cfg.SourceAbuse = sourceAbuse
	throttle, err := ResolveSMTPSubmissionReputationThrottle(cfg.ReputationThrottle)
	if err != nil {
		return cfg, err
	}
	cfg.ReputationThrottle = throttle
	proxyProtocol, err := ResolveSMTPSubmissionProxyProtocol(cfg.ProxyProtocol)
	if err != nil {
		return cfg, err
	}
	cfg.ProxyProtocol = proxyProtocol

	return cfg, nil
}

// ResolveSMTPSubmissionProxyProtocol parses the trusted proxies of the PROXY protocol.
func ResolveSMTPSubmissionProxyProtocol(cfg SMTPSubmissionProxyProtocol) (SMTPSubmissionProxyProtocol, error) {
	cfg.Proxies = make([]netip.Prefix, 0, len(cfg.TrustedProxies))
	for _, raw := range cfg.TrustedProxies {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil {
			return cfg, fmt.Errorf("smtp_submission.proxy_protocol.trusted_proxies: %q is not a CIDR: %w", raw, err)
		}
		prefix, err = unmapPrefix(prefix)
		if err != nil {
			return cfg, fmt.Errorf("smtp_submission.proxy_protocol.trusted_proxies: %q: %w", raw, err)
		}
		cfg.Proxies = append(cfg.Proxies, prefix.Masked())
	}
	return cfg, nil
}

// unmapPrefix writes an IPv4-mapped IPv6 prefix (::ffff:a.b.c.d/n) as the IPv4 prefix it covers,
// since a proxy's address is compared in its IPv4 form. A prefix wider than the mapped range
// mixes IPv4 and IPv6 and is refused.
func unmapPrefix(prefix netip.Prefix) (netip.Prefix, error) {
	if !prefix.Addr().Is4In6() {
		return prefix, nil
	}
	if prefix.Bits() < 96 {
		return prefix, fmt.Errorf("an IPv4-mapped prefix must be /96 or longer; write it as an IPv4 CIDR")
	}
	return netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96), nil
}

// ResolveSMTPSubmissionSourceAbuse normalizes and validates public submission
// source-IP controls.
func ResolveSMTPSubmissionSourceAbuse(cfg SMTPSubmissionSourceAbuse) (SMTPSubmissionSourceAbuse, error) {
	cfg.Backend = strings.ToLower(strings.TrimSpace(cfg.Backend))
	if cfg.Backend == "" {
		cfg.Backend = DefaultSMTPSubmissionSourceAbuseBackend
	}
	if cfg.Backend != "memory" && cfg.Backend != "valkey" {
		return cfg, fmt.Errorf("smtp_submission.source_abuse.backend must be memory or valkey")
	}

	valkey, err := resolveSourceAbuseValkey(cfg.Backend, cfg.Valkey)
	cfg.Valkey = valkey
	if err != nil {
		return cfg, err
	}
	return resolveSourceAbuseLimits(cfg)
}

// resolveSourceAbuseValkey trims and fills the limiter's Valkey settings; the default address
// applies only to the valkey backend.
func resolveSourceAbuseValkey(backend string, cfg SMTPSubmissionSourceAbuseValkey) (SMTPSubmissionSourceAbuseValkey, error) {
	cfg.Username = strings.TrimSpace(cfg.Username)
	cfg.Password = strings.TrimSpace(cfg.Password)
	cfg.TLSCAFile = strings.TrimSpace(cfg.TLSCAFile)
	cfg.TLSServerName = strings.TrimSpace(cfg.TLSServerName)
	cfg.KeyPrefix = strings.Trim(strings.TrimSpace(cfg.KeyPrefix), ":")
	if cfg.KeyPrefix == "" {
		cfg.KeyPrefix = DefaultSMTPSubmissionSourceAbuseValkeyKeyPrefix
	}
	if cfg.ConnectTimeoutSeconds < 0 {
		return cfg, fmt.Errorf("smtp_submission.source_abuse.valkey.connect_timeout_seconds must be non-negative")
	}
	if cfg.ConnectTimeoutSeconds == 0 {
		cfg.ConnectTimeoutSeconds = DefaultSMTPSubmissionSourceAbuseValkeyConnect
	}
	for i, address := range cfg.Addresses {
		cfg.Addresses[i] = strings.TrimSpace(address)
	}
	cfg.Addresses = nonEmptyStrings(cfg.Addresses)
	if backend == "valkey" && len(cfg.Addresses) == 0 {
		cfg.Addresses = []string{DefaultSMTPSubmissionSourceAbuseValkeyAddress}
	}
	if cfg.DB < 0 {
		return cfg, fmt.Errorf("smtp_submission.source_abuse.valkey.db must be non-negative")
	}
	return cfg, nil
}

// resolveSourceAbuseLimits fills and validates the per-source session, concurrency,
// failed-authentication, lockout, and reservation limits.
func resolveSourceAbuseLimits(cfg SMTPSubmissionSourceAbuse) (SMTPSubmissionSourceAbuse, error) {
	if cfg.SessionRatePerMinute < 0 {
		return cfg, fmt.Errorf("smtp_submission.source_abuse.session_rate_per_minute must be non-negative")
	}
	if cfg.SessionRatePerMinute == 0 {
		cfg.SessionRatePerMinute = DefaultSMTPSubmissionSourceSessionRate
	}
	if cfg.SessionBurst < 0 {
		return cfg, fmt.Errorf("smtp_submission.source_abuse.session_burst must be non-negative")
	}
	if cfg.SessionBurst == 0 {
		cfg.SessionBurst = DefaultSMTPSubmissionSourceSessionBurst
	}
	if cfg.MaxConcurrentSessions < 0 {
		return cfg, fmt.Errorf("smtp_submission.source_abuse.max_concurrent_sessions must be non-negative")
	}
	if cfg.MaxConcurrentSessions == 0 {
		cfg.MaxConcurrentSessions = DefaultSMTPSubmissionSourceMaxConcurrency
	}
	if cfg.FailedAuthRatePerMinute < 0 {
		return cfg, fmt.Errorf("smtp_submission.source_abuse.failed_auth_rate_per_minute must be non-negative")
	}
	if cfg.FailedAuthRatePerMinute == 0 {
		cfg.FailedAuthRatePerMinute = DefaultSMTPSubmissionFailedAuthRate
	}
	if cfg.FailedAuthBurst < 0 {
		return cfg, fmt.Errorf("smtp_submission.source_abuse.failed_auth_burst must be non-negative")
	}
	if cfg.FailedAuthBurst == 0 {
		cfg.FailedAuthBurst = DefaultSMTPSubmissionFailedAuthBurst
	}
	if cfg.AuthLockoutSeconds < 0 {
		return cfg, fmt.Errorf("smtp_submission.source_abuse.auth_lockout_seconds must be non-negative")
	}
	if cfg.AuthLockoutSeconds == 0 {
		cfg.AuthLockoutSeconds = DefaultSMTPSubmissionAuthLockoutSeconds
	}
	if cfg.ReservationTTLSeconds < 0 {
		return cfg, fmt.Errorf("smtp_submission.source_abuse.reservation_ttl_seconds must be non-negative")
	}
	if cfg.ReservationTTLSeconds == 0 {
		cfg.ReservationTTLSeconds = DefaultSMTPSubmissionSourceReservationTTL
	}
	return cfg, nil
}

// ResolveSMTPSubmissionReputationThrottle fills unset reputation-throttle
// fields with service defaults, validating explicit values.
func ResolveSMTPSubmissionReputationThrottle(cfg SMTPSubmissionReputationThrottle) (SMTPSubmissionReputationThrottle, error) {
	cfg.Backend = strings.ToLower(strings.TrimSpace(cfg.Backend))
	if cfg.Backend == "" {
		cfg.Backend = DefaultSMTPSubmissionThrottleBackend
	}
	switch cfg.Backend {
	case "memory", "valkey":
	default:
		return cfg, fmt.Errorf("smtp_submission.reputation_throttle.backend must be memory or valkey")
	}

	cfg.Valkey.Username = strings.TrimSpace(cfg.Valkey.Username)
	cfg.Valkey.Password = strings.TrimSpace(cfg.Valkey.Password)
	cfg.Valkey.TLSCAFile = strings.TrimSpace(cfg.Valkey.TLSCAFile)
	cfg.Valkey.TLSServerName = strings.TrimSpace(cfg.Valkey.TLSServerName)
	cfg.Valkey.KeyPrefix = strings.Trim(strings.TrimSpace(cfg.Valkey.KeyPrefix), ":")
	if cfg.Valkey.KeyPrefix == "" {
		cfg.Valkey.KeyPrefix = DefaultSMTPSubmissionThrottleValkeyKeyPrefix
	}
	if cfg.Valkey.ConnectTimeoutSeconds < 0 {
		return cfg, fmt.Errorf("smtp_submission.reputation_throttle.valkey.connect_timeout_seconds must be non-negative")
	}
	if cfg.Valkey.ConnectTimeoutSeconds == 0 {
		cfg.Valkey.ConnectTimeoutSeconds = DefaultSMTPSubmissionThrottleValkeyConnect
	}
	for i, address := range cfg.Valkey.Addresses {
		cfg.Valkey.Addresses[i] = strings.TrimSpace(address)
	}
	cfg.Valkey.Addresses = nonEmptyStrings(cfg.Valkey.Addresses)
	if cfg.Backend == "valkey" && len(cfg.Valkey.Addresses) == 0 {
		cfg.Valkey.Addresses = []string{DefaultSMTPSubmissionThrottleValkeyAddress}
	}
	if cfg.Valkey.DB < 0 {
		return cfg, fmt.Errorf("smtp_submission.reputation_throttle.valkey.db must be non-negative")
	}
	if cfg.ReservationTTLSeconds < 0 {
		return cfg, fmt.Errorf("smtp_submission.reputation_throttle.reservation_ttl_seconds must be non-negative")
	}
	if cfg.ReservationTTLSeconds == 0 {
		cfg.ReservationTTLSeconds = DefaultSMTPSubmissionThrottleReservationTTL
	}
	return cfg, nil
}

// ResolveSMTPSubmissionSecrets fills SMTP submission credentials from the
// secret provider, rejecting inline secrets that bypass Vault-backed
// resolution.
func ResolveSMTPSubmissionSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg SMTPSubmission) (SMTPSubmission, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if !cfg.ReputationThrottle.Valkey.PasswordRef.IsZero() {
		password, err := provider.ReadSecret(ctx, cfg.ReputationThrottle.Valkey.PasswordRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("smtp_submission.reputation_throttle.valkey.password_ref: %w", err)
		}
		cfg.ReputationThrottle.Valkey.Password = password
	}
	if !cfg.SourceAbuse.Valkey.PasswordRef.IsZero() {
		password, err := provider.ReadSecret(ctx, cfg.SourceAbuse.Valkey.PasswordRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("smtp_submission.source_abuse.valkey.password_ref: %w", err)
		}
		cfg.SourceAbuse.Valkey.Password = password
	}
	return cfg, nil
}
