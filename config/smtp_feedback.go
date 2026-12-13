// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"fmt"
	"net/url"
	"strings"
)

// SMTPFeedback holds HTTP and worker settings for automatic feedback ingestion.
type SMTPFeedback struct {
	Addr                   string                        `koanf:"addr"`
	ReadTimeoutSeconds     int                           `koanf:"read_timeout_seconds"`
	WriteTimeoutSeconds    int                           `koanf:"write_timeout_seconds"`
	ShutdownTimeoutSeconds int                           `koanf:"shutdown_timeout_seconds"`
	StreamName             string                        `koanf:"stream_name"`
	Subject                string                        `koanf:"subject"`
	RawSubject             string                        `koanf:"raw_subject"`
	ConsumerName           string                        `koanf:"consumer_name"`
	RawConsumerName        string                        `koanf:"raw_consumer_name"`
	AckWaitSeconds         int                           `koanf:"ack_wait_seconds"`
	MaxPending             int                           `koanf:"max_pending"`
	MaxReportBytes         int64                         `koanf:"max_report_bytes"`
	ReportDomains          []string                      `koanf:"report_domains"`
	OneClick               SMTPFeedbackOneClick          `koanf:"one_click"`
	GlobalSuppression      SMTPFeedbackGlobalSuppression `koanf:"global_suppression"`
	Learning               SMTPFeedbackLearning          `koanf:"learning"`
}

// SMTPFeedbackOneClick controls RFC 8058 one-click unsubscribe tokens and URL forwarding.
type SMTPFeedbackOneClick struct {
	BaseURL               string      `koanf:"base_url"`
	TokenIssuer           string      `koanf:"token_issuer"`
	TokenAudience         string      `koanf:"token_audience"`
	TokenTTLSeconds       int         `koanf:"token_ttl_seconds"`
	ForwardTimeoutSeconds int         `koanf:"forward_timeout_seconds"`
	Signing               HMACKeyRing `koanf:"signing"`
}

// SMTPFeedbackGlobalSuppression controls escalation from tenant feedback to platform suppressions.
type SMTPFeedbackGlobalSuppression struct {
	DistinctTenantThreshold int `koanf:"distinct_tenant_threshold"`
	WindowDays              int `koanf:"window_days"`
}

// SMTPFeedbackLearning controls public tenant spam/ham learning endpoint guards.
type SMTPFeedbackLearning struct {
	PreAuthRatePerMinute float64 `koanf:"pre_auth_rate_per_minute"`
	PreAuthBurst         int     `koanf:"pre_auth_burst"`
	TenantRatePerMinute  float64 `koanf:"tenant_rate_per_minute"`
	TenantBurst          int     `koanf:"tenant_burst"`
	MaxConcurrency       int     `koanf:"max_concurrency"`
}

// ResolveSMTPFeedback normalizes and validates the feedback service settings.
func ResolveSMTPFeedback(cfg SMTPFeedback) (SMTPFeedback, error) {
	return ResolveSMTPFeedbackForEnv("", cfg)
}

// ResolveSMTPFeedbackForEnv normalizes and validates the feedback service settings.
func ResolveSMTPFeedbackForEnv(env string, cfg SMTPFeedback) (SMTPFeedback, error) {
	cfg = resolveSMTPFeedbackIntake(cfg)
	oneClick, err := resolveSMTPFeedbackOneClick(env, cfg.OneClick)
	cfg.OneClick = oneClick
	if err != nil {
		return cfg, err
	}
	if cfg.GlobalSuppression.DistinctTenantThreshold <= 0 {
		cfg.GlobalSuppression.DistinctTenantThreshold = DefaultSMTPFeedbackGlobalThreshold
	}
	if cfg.GlobalSuppression.WindowDays <= 0 {
		cfg.GlobalSuppression.WindowDays = DefaultSMTPFeedbackGlobalWindowDays
	}
	cfg.Learning = applySMTPFeedbackLearningDefaults(cfg.Learning)
	return cfg, nil
}

// resolveSMTPFeedbackIntake trims and fills the listener, stream, and consumer settings that take
// in reports.
func resolveSMTPFeedbackIntake(cfg SMTPFeedback) SMTPFeedback {
	cfg.Addr = strings.TrimSpace(cfg.Addr)
	cfg.StreamName = strings.TrimSpace(cfg.StreamName)
	cfg.Subject = strings.TrimSpace(cfg.Subject)
	cfg.RawSubject = strings.TrimSpace(cfg.RawSubject)
	cfg.ConsumerName = strings.TrimSpace(cfg.ConsumerName)
	cfg.RawConsumerName = strings.TrimSpace(cfg.RawConsumerName)
	cfg.ReportDomains = normalizeDomainList(cfg.ReportDomains)

	if cfg.Addr == "" {
		cfg.Addr = DefaultSMTPFeedbackAddr
	}
	if cfg.ReadTimeoutSeconds <= 0 {
		cfg.ReadTimeoutSeconds = DefaultSMTPFeedbackReadTimeout
	}
	if cfg.WriteTimeoutSeconds <= 0 {
		cfg.WriteTimeoutSeconds = DefaultSMTPFeedbackWriteTimeout
	}
	if cfg.ShutdownTimeoutSeconds <= 0 {
		cfg.ShutdownTimeoutSeconds = DefaultSMTPFeedbackShutdownTimeout
	}
	if cfg.StreamName == "" {
		cfg.StreamName = DefaultSMTPFeedbackStreamName
	}
	if cfg.Subject == "" {
		cfg.Subject = DefaultSMTPFeedbackSubject
	}
	if cfg.RawSubject == "" {
		cfg.RawSubject = DefaultSMTPFeedbackRawSubject
	}
	if cfg.ConsumerName == "" {
		cfg.ConsumerName = DefaultSMTPFeedbackConsumerName
	}
	if cfg.RawConsumerName == "" {
		cfg.RawConsumerName = DefaultSMTPFeedbackRawConsumerName
	}
	if cfg.AckWaitSeconds <= 0 {
		cfg.AckWaitSeconds = DefaultSMTPFeedbackAckWaitSeconds
	}
	if cfg.MaxPending <= 0 {
		cfg.MaxPending = DefaultSMTPFeedbackMaxPending
	}
	if cfg.MaxReportBytes <= 0 {
		cfg.MaxReportBytes = DefaultSMTPFeedbackMaxReportBytes
	}
	return cfg
}

// resolveSMTPFeedbackOneClick trims, fills, and validates the one-click unsubscribe endpoint and
// its token signing.
func resolveSMTPFeedbackOneClick(env string, cfg SMTPFeedbackOneClick) (SMTPFeedbackOneClick, error) {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.TokenIssuer = strings.TrimSpace(cfg.TokenIssuer)
	cfg.TokenAudience = strings.TrimSpace(cfg.TokenAudience)
	cfg.Signing.ActiveKID = strings.TrimSpace(cfg.Signing.ActiveKID)
	for i := range cfg.Signing.Keys {
		cfg.Signing.Keys[i].KID = strings.TrimSpace(cfg.Signing.Keys[i].KID)
		cfg.Signing.Keys[i].Secret = strings.TrimSpace(cfg.Signing.Keys[i].Secret)
	}

	if cfg.BaseURL == "" {
		return cfg, fmt.Errorf("smtp_feedback.one_click.base_url must not be empty")
	}
	oneClickURL, err := url.ParseRequestURI(cfg.BaseURL)
	if err != nil {
		return cfg, fmt.Errorf("smtp_feedback.one_click.base_url must be a valid URL: %w", err)
	}
	if oneClickURL.Host == "" || (oneClickURL.Scheme != "https" && !allowInsecureLocalURL(env, oneClickURL)) {
		return cfg, fmt.Errorf("smtp_feedback.one_click.base_url must be an absolute https URL")
	}
	if cfg.TokenIssuer == "" {
		cfg.TokenIssuer = DefaultSMTPFeedbackTokenIssuer
	}
	if cfg.TokenAudience == "" {
		cfg.TokenAudience = DefaultSMTPFeedbackTokenAudience
	}
	if cfg.TokenTTLSeconds <= 0 {
		cfg.TokenTTLSeconds = DefaultSMTPFeedbackTokenTTL
	}
	if cfg.ForwardTimeoutSeconds <= 0 {
		cfg.ForwardTimeoutSeconds = DefaultSMTPFeedbackForwardTimeout
	}
	return cfg, validateHMACSigning(env, "smtp_feedback.one_click.signing", cfg.Signing)
}

// applySMTPFeedbackLearningDefaults fills the learning endpoint's rate and concurrency limits.
func applySMTPFeedbackLearningDefaults(cfg SMTPFeedbackLearning) SMTPFeedbackLearning {
	if cfg.PreAuthRatePerMinute <= 0 {
		cfg.PreAuthRatePerMinute = DefaultSMTPFeedbackLearningPreAuthRatePerMinute
	}
	if cfg.PreAuthBurst <= 0 {
		cfg.PreAuthBurst = DefaultSMTPFeedbackLearningPreAuthBurst
	}
	if cfg.TenantRatePerMinute <= 0 {
		cfg.TenantRatePerMinute = DefaultSMTPFeedbackLearningTenantRatePerMinute
	}
	if cfg.TenantBurst <= 0 {
		cfg.TenantBurst = DefaultSMTPFeedbackLearningTenantBurst
	}
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = DefaultSMTPFeedbackLearningMaxConcurrency
	}
	return cfg
}

// ResolveSMTPFeedbackIngress normalizes only the raw SMTP report settings used by smtp-mta.
func ResolveSMTPFeedbackIngress(cfg SMTPFeedback) SMTPFeedback {
	cfg.StreamName = strings.TrimSpace(cfg.StreamName)
	cfg.RawSubject = strings.TrimSpace(cfg.RawSubject)
	cfg.ReportDomains = normalizeDomainList(cfg.ReportDomains)
	if cfg.StreamName == "" {
		cfg.StreamName = DefaultSMTPFeedbackStreamName
	}
	if cfg.RawSubject == "" {
		cfg.RawSubject = DefaultSMTPFeedbackRawSubject
	}
	if cfg.MaxReportBytes <= 0 {
		cfg.MaxReportBytes = DefaultSMTPFeedbackMaxReportBytes
	}
	return cfg
}

// ResolveSMTPFeedbackProducer normalizes the one-click settings used by SMTP egress.
// Empty base_url or signing keys disable header injection instead of failing startup.
func ResolveSMTPFeedbackProducer(env string, cfg SMTPFeedback) (SMTPFeedback, bool, error) {
	cfg.OneClick.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.OneClick.BaseURL), "/")
	cfg.OneClick.TokenIssuer = strings.TrimSpace(cfg.OneClick.TokenIssuer)
	cfg.OneClick.TokenAudience = strings.TrimSpace(cfg.OneClick.TokenAudience)
	cfg.OneClick.Signing.ActiveKID = strings.TrimSpace(cfg.OneClick.Signing.ActiveKID)
	for i := range cfg.OneClick.Signing.Keys {
		cfg.OneClick.Signing.Keys[i].KID = strings.TrimSpace(cfg.OneClick.Signing.Keys[i].KID)
		cfg.OneClick.Signing.Keys[i].Secret = strings.TrimSpace(cfg.OneClick.Signing.Keys[i].Secret)
	}
	if cfg.OneClick.BaseURL == "" || cfg.OneClick.Signing.ActiveKID == "" || len(cfg.OneClick.Signing.Keys) == 0 {
		return cfg, false, nil
	}
	oneClickURL, err := url.ParseRequestURI(cfg.OneClick.BaseURL)
	if err != nil {
		return cfg, false, fmt.Errorf("smtp_feedback.one_click.base_url must be a valid URL: %w", err)
	}
	if oneClickURL.Host == "" || (oneClickURL.Scheme != "https" && !allowInsecureLocalURL(env, oneClickURL)) {
		return cfg, false, fmt.Errorf("smtp_feedback.one_click.base_url must be an absolute https URL")
	}
	if cfg.OneClick.TokenIssuer == "" {
		cfg.OneClick.TokenIssuer = DefaultSMTPFeedbackTokenIssuer
	}
	if cfg.OneClick.TokenAudience == "" {
		cfg.OneClick.TokenAudience = DefaultSMTPFeedbackTokenAudience
	}
	if cfg.OneClick.TokenTTLSeconds <= 0 {
		cfg.OneClick.TokenTTLSeconds = DefaultSMTPFeedbackTokenTTL
	}
	if cfg.OneClick.ForwardTimeoutSeconds <= 0 {
		cfg.OneClick.ForwardTimeoutSeconds = DefaultSMTPFeedbackForwardTimeout
	}
	if err := validateHMACSigning(env, "smtp_feedback.one_click.signing", cfg.OneClick.Signing); err != nil {
		return cfg, false, err
	}
	return cfg, true, nil
}

func allowInsecureLocalURL(env string, u *url.URL) bool {
	if !strings.EqualFold(strings.TrimSpace(env), "development") || u == nil || u.Scheme != "http" {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func normalizeDomainList(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}
