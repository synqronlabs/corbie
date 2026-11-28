package config

import (
	"context"
	"fmt"
	"strings"
)

// SMTPMTA holds the bootstrap listener settings for the inbound MTA edge.
// The TLS certificate is loaded separately from Vault at runtime.
type SMTPMTA struct {
	Domain     string            `koanf:"domain"`
	Addr       string            `koanf:"addr"`
	Probes     ProbeServer       `koanf:"probes"`
	TLS        SMTPMTATLS        `koanf:"tls"`
	RateLimits SMTPMTARateLimits `koanf:"rate_limits"`
	Forwarding SMTPMTAForwarding `koanf:"forwarding"`
}

// SMTPMTAForwarding configures validation of platform SRS return recipients.
type SMTPMTAForwarding struct {
	Domain string      `koanf:"domain"`
	SRS    HMACKeyRing `koanf:"srs"`
}

// SMTPMTATLS identifies the Vault secret that stores the STARTTLS
// certificate material for the inbound MTA listener.
type SMTPMTATLS struct {
	SecretPath             string `koanf:"secret_path"`
	RefreshIntervalSeconds int    `koanf:"refresh_interval_seconds"`
}

// SMTPMTARateLimits holds abuse controls for the public-facing inbound MTA.
// Database overrides are deliberately limited to the DefaultPolicy shape.
type SMTPMTARateLimits struct {
	Enabled                 bool                    `koanf:"enabled"`
	Backend                 string                  `koanf:"backend"`
	Valkey                  SMTPMTARateLimitValkey  `koanf:"valkey"`
	DefaultPolicy           SMTPMTARateLimitPolicy  `koanf:"default_policy"`
	Source                  SMTPMTASourceRateLimits `koanf:"source"`
	AutoReply               SMTPMTAAutoReplyLimits  `koanf:"auto_reply"`
	MaxConcurrentSessions   int                     `koanf:"max_concurrent_sessions"`
	MaxConcurrentData       int                     `koanf:"max_concurrent_data"`
	MaxRecipientsPerMessage int                     `koanf:"max_recipients_per_message"`
	MaxMessageBytes         int64                   `koanf:"max_message_bytes"`
	ReservationTTLSeconds   int                     `koanf:"reservation_ttl_seconds"`
	PolicyCacheTTLSeconds   int                     `koanf:"policy_cache_ttl_seconds"`
}

// SMTPMTAAutoReplyLimits controls generated auto-reply volume using the same
// memory or Valkey backend as the public MTA admission limiter.
type SMTPMTAAutoReplyLimits struct {
	Enabled                  bool    `koanf:"enabled"`
	TenantRatePerMinute      float64 `koanf:"tenant_rate_per_minute"`
	TemplateRatePerMinute    float64 `koanf:"template_rate_per_minute"`
	SenderRatePerMinute      float64 `koanf:"sender_rate_per_minute"`
	Burst                    int     `koanf:"burst"`
	RecipientCooldownSeconds int     `koanf:"recipient_cooldown_seconds"`
}

// SMTPMTARateLimitValkey holds Valkey connection settings used by the
// distributed limiter backend.
type SMTPMTARateLimitValkey struct {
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

// SMTPMTARateLimitPolicy is the scoped policy shape supported by config
// defaults and global/tenant/listener overrides.
type SMTPMTARateLimitPolicy struct {
	MessageRatePerMinute   float64 `koanf:"message_rate_per_minute" json:"message_rate_per_minute"`
	RecipientRatePerMinute float64 `koanf:"recipient_rate_per_minute" json:"recipient_rate_per_minute"`
	TaskRatePerMinute      float64 `koanf:"task_rate_per_minute" json:"task_rate_per_minute"`
	Burst                  int     `koanf:"burst" json:"burst"`
	MaxConcurrency         int     `koanf:"max_concurrency" json:"max_concurrency"`
}

// SMTPMTASourceRateLimits applies pre-authentication controls to source IPs.
type SMTPMTASourceRateLimits struct {
	SessionRatePerMinute          float64 `koanf:"session_rate_per_minute"`
	RecipientRatePerMinute        float64 `koanf:"recipient_rate_per_minute"`
	DataRatePerMinute             float64 `koanf:"data_rate_per_minute"`
	InvalidRecipientRatePerMinute float64 `koanf:"invalid_recipient_rate_per_minute"`
	Burst                         int     `koanf:"burst"`
	InvalidRecipientBurst         int     `koanf:"invalid_recipient_burst"`
	MaxConcurrency                int     `koanf:"max_concurrency"`
}

// ResolveSMTPMTA normalizes and validates the smtp-mta listener config.
func ResolveSMTPMTA(cfg SMTPMTA) (SMTPMTA, error) {
	cfg.Domain = strings.TrimSpace(cfg.Domain)
	cfg.Addr = strings.TrimSpace(cfg.Addr)
	cfg.Probes.Addr = strings.TrimSpace(cfg.Probes.Addr)
	cfg.TLS.SecretPath = strings.TrimSpace(cfg.TLS.SecretPath)
	cfg.Forwarding.Domain = strings.ToLower(strings.Trim(strings.TrimSpace(cfg.Forwarding.Domain), "."))

	if cfg.Domain == "" {
		return cfg, fmt.Errorf("smtp_mta.domain must not be empty")
	}
	if cfg.Addr == "" {
		cfg.Addr = DefaultSMTPMTAAddr
	}
	if cfg.Probes.Addr == "" {
		cfg.Probes.Addr = DefaultSMTPMTAProbeAddr
	}
	if cfg.TLS.SecretPath == "" {
		cfg.TLS.SecretPath = DefaultSMTPMTATLSSecretPath
	}
	if cfg.Forwarding.Domain != "" || cfg.Forwarding.SRS.ActiveKID != "" || len(cfg.Forwarding.SRS.Keys) > 0 {
		if cfg.Forwarding.Domain == "" {
			return cfg, fmt.Errorf("smtp_mta.forwarding.domain must not be empty")
		}
		cfg.Forwarding.SRS.ActiveKID = strings.TrimSpace(cfg.Forwarding.SRS.ActiveKID)
		for i := range cfg.Forwarding.SRS.Keys {
			cfg.Forwarding.SRS.Keys[i].KID = strings.TrimSpace(cfg.Forwarding.SRS.Keys[i].KID)
		}
		if err := validateHMACSigning("", "smtp_mta.forwarding.srs", cfg.Forwarding.SRS); err != nil {
			return cfg, err
		}
	}
	if cfg.TLS.RefreshIntervalSeconds < 0 {
		return cfg, fmt.Errorf("smtp_mta.tls.refresh_interval_seconds must be non-negative")
	}
	if cfg.TLS.RefreshIntervalSeconds == 0 {
		cfg.TLS.RefreshIntervalSeconds = DefaultSMTPTLSRefreshIntervalSeconds
	}
	rateLimits, err := ResolveSMTPMTARateLimits(cfg.RateLimits)
	if err != nil {
		return cfg, err
	}
	cfg.RateLimits = rateLimits

	return cfg, nil
}

// ResolveSMTPMTARateLimits normalizes and validates public MTA admission
// controls.
func ResolveSMTPMTARateLimits(cfg SMTPMTARateLimits) (SMTPMTARateLimits, error) {
	cfg.Backend = strings.ToLower(strings.TrimSpace(cfg.Backend))
	if cfg.Backend == "" {
		cfg.Backend = DefaultSMTPMTARateLimitBackend
	}
	switch cfg.Backend {
	case "memory", "valkey":
	default:
		return cfg, fmt.Errorf("smtp_mta.rate_limits.backend must be memory or valkey")
	}

	valkey, err := resolveSMTPMTARateLimitValkey(cfg.Backend, cfg.Valkey)
	cfg.Valkey = valkey
	if err != nil {
		return cfg, err
	}

	policy, err := resolveSMTPMTARateLimitPolicy("smtp_mta.rate_limits.default_policy", cfg.DefaultPolicy)
	if err != nil {
		return cfg, err
	}
	cfg.DefaultPolicy = policy

	source, err := resolveSMTPMTASourceRateLimits(cfg.Source)
	if err != nil {
		return cfg, err
	}
	cfg.Source = source
	autoReply, err := resolveSMTPMTAAutoReplyLimits(cfg.AutoReply)
	if err != nil {
		return cfg, err
	}
	cfg.AutoReply = autoReply

	return resolveSMTPMTASessionLimits(cfg)
}

// resolveSMTPMTARateLimitValkey trims and fills the limiter's Valkey settings; the default address
// applies only to the valkey backend.
func resolveSMTPMTARateLimitValkey(backend string, cfg SMTPMTARateLimitValkey) (SMTPMTARateLimitValkey, error) {
	cfg.Username = strings.TrimSpace(cfg.Username)
	cfg.Password = strings.TrimSpace(cfg.Password)
	cfg.TLSCAFile = strings.TrimSpace(cfg.TLSCAFile)
	cfg.TLSServerName = strings.TrimSpace(cfg.TLSServerName)
	cfg.KeyPrefix = strings.Trim(strings.TrimSpace(cfg.KeyPrefix), ":")
	if cfg.KeyPrefix == "" {
		cfg.KeyPrefix = DefaultSMTPMTARateLimitValkeyKeyPrefix
	}
	if cfg.ConnectTimeoutSeconds < 0 {
		return cfg, fmt.Errorf("smtp_mta.rate_limits.valkey.connect_timeout_seconds must be non-negative")
	}
	if cfg.ConnectTimeoutSeconds == 0 {
		cfg.ConnectTimeoutSeconds = DefaultSMTPMTARateLimitValkeyConnectTimeout
	}
	for i, address := range cfg.Addresses {
		cfg.Addresses[i] = strings.TrimSpace(address)
	}
	cfg.Addresses = nonEmptyStrings(cfg.Addresses)
	if backend == "valkey" && len(cfg.Addresses) == 0 {
		cfg.Addresses = []string{DefaultSMTPMTARateLimitValkeyAddress}
	}
	if cfg.DB < 0 {
		return cfg, fmt.Errorf("smtp_mta.rate_limits.valkey.db must be non-negative")
	}
	return cfg, nil
}

// resolveSMTPMTASessionLimits fills and validates the session, message, reservation, and policy
// cache limits.
func resolveSMTPMTASessionLimits(cfg SMTPMTARateLimits) (SMTPMTARateLimits, error) {
	if cfg.MaxConcurrentSessions < 0 {
		return cfg, fmt.Errorf("smtp_mta.rate_limits.max_concurrent_sessions must be non-negative")
	}
	if cfg.MaxConcurrentSessions == 0 {
		cfg.MaxConcurrentSessions = DefaultSMTPMTAMaxConcurrentSessions
	}
	if cfg.MaxConcurrentData < 0 {
		return cfg, fmt.Errorf("smtp_mta.rate_limits.max_concurrent_data must be non-negative")
	}
	if cfg.MaxConcurrentData == 0 {
		cfg.MaxConcurrentData = DefaultSMTPMTAMaxConcurrentData
	}
	if cfg.MaxRecipientsPerMessage < 0 {
		return cfg, fmt.Errorf("smtp_mta.rate_limits.max_recipients_per_message must be non-negative")
	}
	if cfg.MaxRecipientsPerMessage == 0 {
		cfg.MaxRecipientsPerMessage = DefaultSMTPMTAMaxRecipientsPerMessage
	}
	if cfg.MaxMessageBytes < 0 {
		return cfg, fmt.Errorf("smtp_mta.rate_limits.max_message_bytes must be non-negative")
	}
	if cfg.MaxMessageBytes == 0 {
		cfg.MaxMessageBytes = DefaultSMTPMTAMaxMessageBytes
	}
	if cfg.ReservationTTLSeconds < 0 {
		return cfg, fmt.Errorf("smtp_mta.rate_limits.reservation_ttl_seconds must be non-negative")
	}
	if cfg.ReservationTTLSeconds == 0 {
		cfg.ReservationTTLSeconds = DefaultSMTPMTAReservationTTLSeconds
	}
	if cfg.PolicyCacheTTLSeconds < 0 {
		return cfg, fmt.Errorf("smtp_mta.rate_limits.policy_cache_ttl_seconds must be non-negative")
	}
	if cfg.PolicyCacheTTLSeconds == 0 {
		cfg.PolicyCacheTTLSeconds = DefaultSMTPMTAPolicyCacheTTLSeconds
	}
	return cfg, nil
}

func resolveSMTPMTAAutoReplyLimits(limits SMTPMTAAutoReplyLimits) (SMTPMTAAutoReplyLimits, error) {
	if limits.TenantRatePerMinute < 0 {
		return limits, fmt.Errorf("smtp_mta.rate_limits.auto_reply.tenant_rate_per_minute must be non-negative")
	}
	if limits.TenantRatePerMinute == 0 {
		limits.TenantRatePerMinute = DefaultSMTPMTAAutoReplyTenantRatePerMinute
	}
	if limits.TemplateRatePerMinute < 0 {
		return limits, fmt.Errorf("smtp_mta.rate_limits.auto_reply.template_rate_per_minute must be non-negative")
	}
	if limits.TemplateRatePerMinute == 0 {
		limits.TemplateRatePerMinute = DefaultSMTPMTAAutoReplyTemplateRatePerMinute
	}
	if limits.SenderRatePerMinute < 0 {
		return limits, fmt.Errorf("smtp_mta.rate_limits.auto_reply.sender_rate_per_minute must be non-negative")
	}
	if limits.SenderRatePerMinute == 0 {
		limits.SenderRatePerMinute = DefaultSMTPMTAAutoReplySenderRatePerMinute
	}
	if limits.Burst < 0 {
		return limits, fmt.Errorf("smtp_mta.rate_limits.auto_reply.burst must be non-negative")
	}
	if limits.Burst == 0 {
		limits.Burst = DefaultSMTPMTAAutoReplyBurst
	}
	if limits.RecipientCooldownSeconds < 0 {
		return limits, fmt.Errorf("smtp_mta.rate_limits.auto_reply.recipient_cooldown_seconds must be non-negative")
	}
	if limits.RecipientCooldownSeconds == 0 {
		limits.RecipientCooldownSeconds = DefaultSMTPMTAAutoReplyRecipientCooldownSeconds
	}
	return limits, nil
}

func resolveSMTPMTARateLimitPolicy(path string, policy SMTPMTARateLimitPolicy) (SMTPMTARateLimitPolicy, error) {
	if policy.MessageRatePerMinute < 0 {
		return policy, fmt.Errorf("%s.message_rate_per_minute must be non-negative", path)
	}
	if policy.MessageRatePerMinute == 0 {
		policy.MessageRatePerMinute = DefaultSMTPMTARateLimitMessageRatePerMinute
	}
	if policy.RecipientRatePerMinute < 0 {
		return policy, fmt.Errorf("%s.recipient_rate_per_minute must be non-negative", path)
	}
	if policy.RecipientRatePerMinute == 0 {
		policy.RecipientRatePerMinute = DefaultSMTPMTARateLimitRecipientRatePerMinute
	}
	if policy.TaskRatePerMinute < 0 {
		return policy, fmt.Errorf("%s.task_rate_per_minute must be non-negative", path)
	}
	if policy.TaskRatePerMinute == 0 {
		policy.TaskRatePerMinute = DefaultSMTPMTARateLimitTaskRatePerMinute
	}
	if policy.Burst < 0 {
		return policy, fmt.Errorf("%s.burst must be non-negative", path)
	}
	if policy.Burst == 0 {
		policy.Burst = DefaultSMTPMTARateLimitBurst
	}
	if policy.MaxConcurrency < 0 {
		return policy, fmt.Errorf("%s.max_concurrency must be non-negative", path)
	}
	if policy.MaxConcurrency == 0 {
		policy.MaxConcurrency = DefaultSMTPMTARateLimitMaxConcurrency
	}
	return policy, nil
}

func resolveSMTPMTASourceRateLimits(source SMTPMTASourceRateLimits) (SMTPMTASourceRateLimits, error) {
	if source.SessionRatePerMinute < 0 {
		return source, fmt.Errorf("smtp_mta.rate_limits.source.session_rate_per_minute must be non-negative")
	}
	if source.SessionRatePerMinute == 0 {
		source.SessionRatePerMinute = DefaultSMTPMTASourceSessionRatePerMinute
	}
	if source.RecipientRatePerMinute < 0 {
		return source, fmt.Errorf("smtp_mta.rate_limits.source.recipient_rate_per_minute must be non-negative")
	}
	if source.RecipientRatePerMinute == 0 {
		source.RecipientRatePerMinute = DefaultSMTPMTASourceRecipientRatePerMinute
	}
	if source.DataRatePerMinute < 0 {
		return source, fmt.Errorf("smtp_mta.rate_limits.source.data_rate_per_minute must be non-negative")
	}
	if source.DataRatePerMinute == 0 {
		source.DataRatePerMinute = DefaultSMTPMTASourceDataRatePerMinute
	}
	if source.InvalidRecipientRatePerMinute < 0 {
		return source, fmt.Errorf("smtp_mta.rate_limits.source.invalid_recipient_rate_per_minute must be non-negative")
	}
	if source.InvalidRecipientRatePerMinute == 0 {
		source.InvalidRecipientRatePerMinute = DefaultSMTPMTASourceInvalidRatePerMinute
	}
	if source.Burst < 0 {
		return source, fmt.Errorf("smtp_mta.rate_limits.source.burst must be non-negative")
	}
	if source.Burst == 0 {
		source.Burst = DefaultSMTPMTASourceBurst
	}
	if source.InvalidRecipientBurst < 0 {
		return source, fmt.Errorf("smtp_mta.rate_limits.source.invalid_recipient_burst must be non-negative")
	}
	if source.InvalidRecipientBurst == 0 {
		source.InvalidRecipientBurst = DefaultSMTPMTASourceInvalidBurst
	}
	if source.MaxConcurrency < 0 {
		return source, fmt.Errorf("smtp_mta.rate_limits.source.max_concurrency must be non-negative")
	}
	if source.MaxConcurrency == 0 {
		source.MaxConcurrency = DefaultSMTPMTASourceMaxConcurrency
	}
	return source, nil
}

// ResolveSMTPMTASecrets fills SMTP MTA credentials from the secret provider,
// rejecting inline secrets that bypass Vault-backed resolution.
func ResolveSMTPMTASecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg SMTPMTA) (SMTPMTA, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if !cfg.RateLimits.Valkey.PasswordRef.IsZero() {
		password, err := provider.ReadSecret(ctx, cfg.RateLimits.Valkey.PasswordRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("smtp_mta.rate_limits.valkey.password_ref: %w", err)
		}
		cfg.RateLimits.Valkey.Password = password
	}
	if cfg.Forwarding.Domain != "" || cfg.Forwarding.SRS.ActiveKID != "" || len(cfg.Forwarding.SRS.Keys) > 0 {
		var err error
		cfg.Forwarding.SRS, err = ResolveHMACKeyRingSecrets(ctx, provider, serviceName, "smtp_mta.forwarding.srs", cfg.Forwarding.SRS)
		if err != nil {
			return cfg, err
		}
	}
	return cfg, nil
}
