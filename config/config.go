// Package config loads application configuration through a two-phase boot sequence:
//
//  1. Bootstrap: read startup config from environment variables.
//     APP_* vars populate application settings (APP_ENV, APP_SERVICE_NAME,
//     APP_LOG_LEVEL, APP_CONFIG_FILE, APP_LOCAL_SECRET_FILE). Standard VAULT_* vars
//     (VAULT_ADDR, VAULT_TOKEN) are consumed directly by the Vault SDK; VAULT_ROLE_ID,
//     VAULT_SECRET_ID, and VAULT_MOUNT_PATH control how Vault-backed refs resolve.
//
//  2. Settings: load non-sensitive YAML settings and SecretRef pointers. Services
//     resolve sensitive values explicitly through a SecretProvider. Development
//     uses config.local.secrets.yaml; non-development uses HashiCorp Vault KV v2.
//
// The *App config is passed down via dependency injection; there is no global
// config singleton and service-level secrets are not merged into App by Load.
package config

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	vaultapi "github.com/hashicorp/vault/api"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/env"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	yamlv3 "gopkg.in/yaml.v3"

	"corbie.sh/bus"
	"corbie.sh/mail/mailaddr"
	"corbie.sh/secrets"
)

// Service defaults applied when YAML leaves fields unset: listen addresses,
// probe ports, secret paths, timeouts, and rate limits. They keep local
// development working with an empty config; production overrides them.
const (
	DefaultSMTPSubmissionAddr                       = ":587"
	DefaultSMTPSubmissionProbeAddr                  = ":8085"
	DefaultSMTPSubmissionTLSSecretPath              = "services/smtp-submission/tls"
	DefaultSMTPTLSRefreshIntervalSeconds            = 300
	DefaultSMTPSubmissionSourceAbuseBackend         = "memory"
	DefaultSMTPSubmissionSourceAbuseValkeyAddress   = "localhost:6379"
	DefaultSMTPSubmissionSourceAbuseValkeyKeyPrefix = "mxraven:smtp-submission:source-abuse"
	DefaultSMTPSubmissionSourceAbuseValkeyConnect   = 5

	// DefaultNATSAuthCalloutAccount is the client-facing account a minted user
	// JWT targets.
	DefaultNATSAuthCalloutAccount = "CLIENT"

	// DefaultNATSAuthCalloutJWTLifetimeSeconds bounds how long an admitted
	// connection may live before the server ends it.
	DefaultNATSAuthCalloutJWTLifetimeSeconds = 3600
	// DefaultNATSAuthCalloutCacheTTLSeconds bounds how long a successful
	// verification is reused; it must not exceed the JWT lifetime.
	DefaultNATSAuthCalloutCacheTTLSeconds = 60
	// DefaultNATSAuthCalloutCacheEntries bounds process memory for cached
	// verifications.
	DefaultNATSAuthCalloutCacheEntries = 4096
	// DefaultNATSAuthCalloutValkeyKeyPrefix namespaces this service's failure
	// budget. It is its own namespace because the identity is the API key prefix,
	// not a client address.
	DefaultNATSAuthCalloutValkeyKeyPrefix = "mxraven:nats-auth-callout:budget"
	// DefaultNATSAuthCalloutValkeyHashTag keeps every budget key in one cluster
	// slot so the counter and its lock are read together.
	DefaultNATSAuthCalloutValkeyHashTag = "{nats-auth-callout-budget}"
	// DefaultNATSAuthCalloutProbeAddr is the readiness and liveness listen address.
	DefaultNATSAuthCalloutProbeAddr                 = ":8090"
	DefaultSMTPSubmissionSourceSessionRate          = 60.0
	DefaultSMTPSubmissionSourceSessionBurst         = 20
	DefaultSMTPSubmissionSourceMaxConcurrency       = 10
	DefaultSMTPSubmissionFailedAuthRate             = 10.0
	DefaultSMTPSubmissionFailedAuthBurst            = 5
	DefaultSMTPSubmissionAuthLockoutSeconds         = 300
	DefaultSMTPSubmissionSourceReservationTTL       = 600
	DefaultSMTPSubmissionThrottleBackend            = "memory"
	DefaultSMTPSubmissionThrottleValkeyAddress      = "localhost:6379"
	DefaultSMTPSubmissionThrottleValkeyKeyPrefix    = "mxraven:smtp-submission:reputation-throttle"
	DefaultSMTPSubmissionThrottleValkeyConnect      = 5
	DefaultSMTPSubmissionThrottleRecipientRate      = 6000.0
	DefaultSMTPSubmissionThrottleBurst              = 200
	DefaultSMTPSubmissionThrottleMaxConcurrency     = 50
	DefaultSMTPSubmissionThrottleReservationTTL     = 300
	DefaultSMTPSubmissionThrottleMinRateMultiplier  = 0.05
	DefaultSMTPMTAAddr                              = ":25"
	DefaultSMTPMTAProbeAddr                         = ":8086"
	DefaultSMTPMTATLSSecretPath                     = "services/smtp-mta/tls"
	DefaultSMTPMTARateLimitBackend                  = "memory"
	DefaultSMTPMTARateLimitValkeyAddress            = "localhost:6379"
	DefaultSMTPMTARateLimitValkeyKeyPrefix          = "mxraven:smtp-mta:rate-limit"
	DefaultSMTPMTARateLimitValkeyConnectTimeout     = 5
	DefaultSMTPMTARateLimitMessageRatePerMinute     = 600.0
	DefaultSMTPMTARateLimitRecipientRatePerMinute   = 6000.0
	DefaultSMTPMTARateLimitTaskRatePerMinute        = 6000.0
	DefaultSMTPMTARateLimitBurst                    = 200
	DefaultSMTPMTARateLimitMaxConcurrency           = 50
	DefaultSMTPMTAAutoReplyTenantRatePerMinute      = 120.0
	DefaultSMTPMTAAutoReplyTemplateRatePerMinute    = 60.0
	DefaultSMTPMTAAutoReplySenderRatePerMinute      = 60.0
	DefaultSMTPMTAAutoReplyBurst                    = 20
	DefaultSMTPMTAAutoReplyRecipientCooldownSeconds = 86400
	DefaultSMTPMTASourceSessionRatePerMinute        = 120.0
	DefaultSMTPMTASourceRecipientRatePerMinute      = 1200.0
	DefaultSMTPMTASourceDataRatePerMinute           = 120.0
	DefaultSMTPMTASourceInvalidRatePerMinute        = 60.0
	DefaultSMTPMTASourceBurst                       = 50
	DefaultSMTPMTASourceInvalidBurst                = 10
	DefaultSMTPMTASourceMaxConcurrency              = 20
	DefaultSMTPMTAMaxConcurrentSessions             = 1000
	DefaultSMTPMTAMaxConcurrentData                 = 100
	DefaultSMTPMTAMaxRecipientsPerMessage           = 100
	DefaultSMTPMTAMaxMessageBytes                   = 100 * 1024 * 1024
	DefaultSMTPMTAReservationTTLSeconds             = 300
	DefaultSMTPMTAPolicyCacheTTLSeconds             = 30
	DefaultSMTPEgressStreamName                     = bus.SMTPEgressStreamName
	DefaultSMTPEgressProbeAddr                      = ":8087"
	DefaultSMTPEgressSubjectPrefix                  = bus.SMTPEgressSubjectPrefix
	DefaultSMTPEgressSmarthostSubject               = bus.SMTPEgressSmarthostSubject
	DefaultSMTPEgressEHLOHostname                   = "localhost"
	DefaultSMTPEgressAdaptiveWindow                 = 600
	DefaultSMTPEgressAdaptiveMinSamples             = 20
	DefaultSMTPEgressAdaptiveMinRate                = 0.10
	DefaultSMTPEgressAdaptiveRecovery               = 120
	DefaultRawMessageMaxPayloadBytes                = 25 * 1024 * 1024
	DefaultRawMessageTokenIssuer                    = "mxraven.webhook-egress"
	DefaultRawMessageTokenAudience                  = "mxraven.raw-message"
	DefaultMailNotifyTokenIssuer                    = DefaultRawMessageTokenIssuer
	DefaultRawMessageTokenTTL                       = 24 * 60 * 60
	DefaultMailNotifyTokenTTLSeconds                = 25 * 60 * 60
	DefaultS3EgressStreamName                       = bus.S3EgressStreamName
	DefaultS3EgressProbeAddr                        = ":8089"
	DefaultS3EgressSubject                          = bus.S3EgressSubject
	DefaultS3EgressMaxPayloadBytes                  = 25 * 1024 * 1024
	DefaultS3PerBucketRate                          = 10.0
	DefaultS3PerBucketBurst                         = 20
	DefaultS3PerBucketConcurrency                   = 4
	DefaultRawMessageAddr                           = ":8083"
	DefaultRawMessageReadTimeout                    = 15
	DefaultRawMessageWriteTimeout                   = 60
	DefaultRawMessageShutdownTimeout                = 10
	DefaultSMTPFeedbackAddr                         = ":8084"
	DefaultSMTPFeedbackReadTimeout                  = 15
	DefaultSMTPFeedbackWriteTimeout                 = 15
	DefaultSMTPFeedbackShutdownTimeout              = 10
	DefaultSMTPFeedbackStreamName                   = bus.SMTPFeedbackStreamName
	DefaultSMTPFeedbackSubject                      = bus.SMTPFeedbackSubject
	DefaultSMTPFeedbackRawSubject                   = bus.SMTPFeedbackRawSubject
	DefaultSMTPFeedbackConsumerName                 = "smtp-feedback"
	DefaultSMTPFeedbackRawConsumerName              = "smtp-feedback-raw"
	DefaultSMTPFeedbackAckWaitSeconds               = 120
	DefaultSMTPFeedbackMaxPending                   = 1024
	DefaultSMTPFeedbackMaxReportBytes               = 1024 * 1024
	DefaultSMTPFeedbackTokenIssuer                  = "mxraven.smtp-feedback"
	DefaultSMTPFeedbackTokenAudience                = "mxraven.smtp-feedback"
	DefaultSMTPFeedbackTokenTTL                     = 15552000
	DefaultSMTPFeedbackForwardTimeout               = 5
	DefaultSMTPFeedbackGlobalThreshold              = 5
	DefaultSMTPFeedbackGlobalWindowDays             = 90
	DefaultSMTPFeedbackLearningPreAuthRatePerMinute = 60.0
	DefaultSMTPFeedbackLearningPreAuthBurst         = 10
	DefaultSMTPFeedbackLearningTenantRatePerMinute  = 120.0
	DefaultSMTPFeedbackLearningTenantBurst          = 20
	DefaultSMTPFeedbackLearningMaxConcurrency       = 16
	DefaultClickHouseDatabase                       = "default"
	DefaultLedgerWriterStreamName                   = bus.MailLedgerStreamName
	DefaultLedgerWriterProbeAddr                    = ":8090"
	DefaultLedgerWriterSubject                      = bus.MailLedgerSubject
	DefaultLedgerWriterBatchSubject                 = bus.MailLedgerBatchSubject
	DefaultLedgerWriterSubjectWildcard              = bus.MailLedgerSubjectWildcard
	DefaultLedgerWriterConsumerName                 = "ledger-writer"
	DefaultLedgerWriterBatchSize                    = 1000
	DefaultLedgerWriterFlushIntervalMS              = 1000
	DefaultLedgerWriterAckWaitSeconds               = 120
	DefaultLedgerWriterMaxPending                   = 4096
	DefaultLedgerWriterInsertTimeout                = 30
	DefaultAbuseControlProbeAddr                    = ":8091"
	DefaultAbuseControlConsumerName                 = "abuse-control"
	DefaultAbuseControlAckWaitSeconds               = 120
	DefaultAbuseControlMaxPending                   = 1024
	DefaultAbuseControlSweepIntervalSeconds         = 300
	DefaultAbuseControlSweepLookbackSeconds         = 86400
	DefaultAbuseControlSweepLimit                   = 500
	DefaultAbuseControlEvaluationTimeoutSeconds     = 15
	DefaultBillingWorkerProbeAddr                   = ":8093"
	DefaultBillingWorkerSnapshotIntervalSeconds     = 3600
	DefaultBillingWorkerAggregationIntervalSeconds  = 900
	DefaultBillingWorkerUsageEnforcementSeconds     = 60
	DefaultBillingWorkerSnapshotBatchSize           = 500
	DefaultBillingWorkerAggregationBatchSize        = 100
	DefaultBillingWorkerFinalSpoolRetentionSeconds  = 172800
	DefaultOutboundScanStreamName                   = bus.OutboundScanStreamName
	DefaultOutboundScanSubject                      = bus.OutboundScanSubject
	DefaultOutboundScanConsumerName                 = "outbound-scan"
	DefaultOutboundScanProbeAddr                    = ":8092"
	DefaultOutboundScanAckWaitSeconds               = 120
	DefaultOutboundScanMaxPending                   = 512
	DefaultOutboundScanMaxDeliver                   = 5
	DefaultOutboundScanMaxMessageBytes              = 25 * 1024 * 1024
	DefaultOutboundScanSweepIntervalSeconds         = 300
	DefaultOutboundScanFindingWindowSeconds         = 86400
	DefaultOutboundScanFindingMinScanned            = 20
	DefaultOutboundScanSpamRateHighThreshold        = 0.20
	DefaultOutboundScanSpamRateCriticalThreshold    = 0.50
	DefaultOutboundScanMalwareHighCount             = 1
	DefaultOutboundScanMalwareCriticalCount         = 3
	DefaultMessageSpoolRoot                         = "temp/mxraven-spool"
	DefaultMessageSpoolWorkRoot                     = "temp/mxraven-work"
	DefaultRspamdAddr                               = "http://localhost:11333"
	DefaultRspamdControllerAddr                     = "http://localhost:11334"
	DefaultRspamdTimeoutSeconds                     = 30
	DefaultControlPlaneAddr                         = ":8080"
	DefaultControlPlaneRateLimitBackend             = "valkey"
	DefaultControlPlaneRateLimitValkeyAddress       = "localhost:6379"
	DefaultControlPlaneRateLimitValkeyKeyPrefix     = "mxraven:control-plane:rate-limit"
	DefaultControlPlaneRateLimitValkeyConnect       = 5
	DefaultControlPlaneAuthClockSkew                = 30
	DefaultControlPlaneJWKSRefresh                  = 300
	DefaultControlPlaneJWKSFetch                    = 10
	DefaultZitadelAdminTimeout                      = 30
	DefaultControlPlaneTurnstileVerifyURL           = "https://challenges.cloudflare.com/turnstile/v0/siteverify"
	DefaultControlPlaneTurnstileTimeout             = 5
	DefaultControlPlaneRegistrationPerMinute        = 10
	DefaultControlPlaneRegistrationBurst            = 3
	DefaultSchedulerIdentityScan                    = 60
	DefaultSchedulerIdentityDrift                   = 21600
	DefaultSchedulerIdentityJitter                  = 900
	DefaultSchedulerIdentityScanLimit               = 100
	DefaultSchedulerIdentityAttempts                = 10
	DefaultSchedulerIdentityZitadelMS               = 250
	DefaultSchedulerWorkflowLease                   = 900
	DefaultSchedulerProbeAddr                       = ":8082"
)

// Bootstrap holds the minimum config needed to start the application and reach
// Vault. All values are sourced exclusively from environment variables.
type Bootstrap struct {
	Env               string    `koanf:"env"`                 // APP_ENV
	ServiceName       string    `koanf:"service_name"`        // APP_SERVICE_NAME
	LogLevel          string    `koanf:"log_level"`           // APP_LOG_LEVEL
	ConfigFile        string    `koanf:"config_file"`         // APP_CONFIG_FILE
	ConfigOverlayFile string    `koanf:"config_overlay_file"` // APP_CONFIG_OVERLAY_FILE
	LocalSecretFile   string    `koanf:"local_secret_file"`   // APP_LOCAL_SECRET_FILE
	Vault             VaultBoot `koanf:"vault"`
}

// VaultBoot contains the Vault parameters not handled natively by the Vault SDK.
// VAULT_ADDR and VAULT_TOKEN are read directly by vaultapi.DefaultConfig().
type VaultBoot struct {
	RoleID                string `koanf:"role_id"`                 // VAULT_ROLE_ID   — AppRole auth
	SecretID              string `koanf:"secret_id"`               // VAULT_SECRET_ID — AppRole auth
	MountPath             string `koanf:"mount_path"`              // VAULT_MOUNT_PATH (default: "secret")
	RenewIncrementSeconds int    `koanf:"renew_increment_seconds"` // VAULT_RENEW_INCREMENT_SECONDS (optional)
}

// SecretRef points at one field inside a provider-backed secret object. Runtime
// services resolve these references through a SecretProvider instead of carrying
// raw sensitive values in App.
// SecretRef points at one Vault KV field, with {service} templating for
// per-service paths. An empty Path and Field means no secret is configured.
type SecretRef struct {
	Path  string `koanf:"path"`
	Field string `koanf:"field"`
}

// IsZero reports whether no secret reference is configured.
func (r SecretRef) IsZero() bool {
	return strings.TrimSpace(r.Path) == "" && strings.TrimSpace(r.Field) == ""
}

func (r SecretRef) normalized(serviceName string) (SecretRef, error) {
	r.Path = strings.Trim(strings.TrimSpace(strings.ReplaceAll(r.Path, "{service}", strings.TrimSpace(serviceName))), "/")
	r.Field = strings.TrimSpace(r.Field)
	if r.Path == "" {
		return r, fmt.Errorf("secret ref path must not be empty")
	}
	if r.Field == "" {
		return r, fmt.Errorf("secret ref field must not be empty")
	}
	return r, nil
}

// App is the fully resolved configuration available after the boot sequence.
type App struct {
	Env             string          `koanf:"env"`
	ServiceName     string          `koanf:"service_name"`
	LogLevel        string          `koanf:"log_level"`
	DB              Database        `koanf:"db"`
	NATS            NATS            `koanf:"nats"`
	NATSTier        NATSTier        `koanf:"nats_client_tier"`
	ClickHouse      ClickHouse      `koanf:"clickhouse"`
	MessageSpool    MessageSpool    `koanf:"message_spool"`
	Etcd            Etcd            `koanf:"etcd"`
	SMTPSubmission  SMTPSubmission  `koanf:"smtp_submission"`
	SMTPMTA         SMTPMTA         `koanf:"smtp_mta"`
	SMTPEgress      SMTPEgress      `koanf:"smtp_egress"`
	ScriptHTTP      ScriptHTTP      `koanf:"script_http"`
	MailNotify      MailNotify      `koanf:"mail_notify"`
	S3Egress        S3Egress        `koanf:"s3_egress"`
	LedgerWriter    LedgerWriter    `koanf:"ledger_writer"`
	AbuseControl    AbuseControl    `koanf:"abuse_control"`
	Paddle          PaddleBilling   `koanf:"paddle"`
	BillingWorker   BillingWorker   `koanf:"billing_worker"`
	OutboundScan    OutboundScan    `koanf:"outbound_scan"`
	RawMessage      RawMessageHTTP  `koanf:"raw_message"`
	SMTPFeedback    SMTPFeedback    `koanf:"smtp_feedback"`
	Rspamd          Rspamd          `koanf:"rspamd"`
	ControlPlane    ControlPlane    `koanf:"control_plane"`
	Scheduler       Scheduler       `koanf:"scheduler"`
	NATSAuthCallout NATSAuthCallout `koanf:"nats_auth_callout"`
}

// NATSAuthCallout configures the client notification authorization callout that
// admits API-key authenticated clients to the client-facing NATS tier.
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
// own: the budget is keyed by API key prefix rather than by client address.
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

// ControlPlane holds the HTTP server settings for the control-plane API.
type ControlPlane struct {
	Addr         string                   `koanf:"addr"`
	RateLimits   ControlPlaneRateLimits   `koanf:"rate_limits"`
	DNS          ControlPlaneDNS          `koanf:"dns"`
	Auth         ControlPlaneAuth         `koanf:"auth"`
	Zitadel      ControlPlaneZitadel      `koanf:"zitadel"`
	PlatformMail ControlPlanePlatformMail `koanf:"platform_mail"`
	// ForwardingVerification is the retired name of PlatformMail. It is read only
	// so a configuration that still uses the old section fails with a rename
	// instruction instead of silently dropping its settings.
	ForwardingVerification ControlPlaneLegacyForwardingVerification `koanf:"forwarding_verification"`
	Registration           ControlPlaneRegistration                 `koanf:"registration"`
}

// ControlPlaneRateLimits configures distributed tenant API rate limiting.
type ControlPlaneRateLimits struct {
	Enabled bool                        `koanf:"enabled"`
	Backend string                      `koanf:"backend"`
	Valkey  ControlPlaneRateLimitValkey `koanf:"valkey"`
}

// ControlPlaneRateLimitValkey holds Valkey connection settings for API rate limiting.
type ControlPlaneRateLimitValkey struct {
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

// ControlPlanePlatformMail configures the platform's own transactional email:
// the messages mxRaven sends to customers about their workspace, account, and
// mail service. They are sent as a platform identity and never through a
// customer listener, so they are not customer mail and carry no customer
// reputation.
type ControlPlanePlatformMail struct {
	Enabled bool `koanf:"enabled"`
	// FromAddress is the mailbox every message is sent as. It must belong to a
	// platform domain, never a customer domain.
	FromAddress string `koanf:"from_address"`
	// ReplyToAddress is the monitored mailbox a reply reaches. Several kinds
	// invite the recipient to reply, so it is required when enabled.
	ReplyToAddress string `koanf:"reply_to_address"`
	// SupportAddress is the address shown in every message footer.
	SupportAddress string `koanf:"support_address"`
	// DashboardBaseURL is the absolute base of the customer dashboard. A kind's
	// action link is built below it.
	DashboardBaseURL string `koanf:"dashboard_base_url"`
	// SiteBaseURL is the absolute base of the public site, which serves the
	// customer documentation under /docs/.
	SiteBaseURL string `koanf:"site_base_url"`
	// ConfirmationBaseURL is the dashboard page that consumes a forwarding
	// destination verification token. The token travels in the URL fragment, so
	// it never reaches an HTTP request log.
	ConfirmationBaseURL string                       `koanf:"confirmation_base_url"`
	SMTP                ControlPlanePlatformMailSMTP `koanf:"smtp"`
}

// ControlPlanePlatformMailSMTP configures the authenticated submission
// connection used to deliver platform mail.
type ControlPlanePlatformMailSMTP struct {
	Host                  string    `koanf:"host"`
	Port                  int       `koanf:"port"`
	TLSMode               string    `koanf:"tls_mode"`
	EHLOHostname          string    `koanf:"ehlo_hostname"`
	Username              string    `koanf:"username"` // deprecated inline secret; rejected by Load.
	Password              string    `koanf:"password"` // deprecated inline secret; rejected by Load.
	UsernameRef           SecretRef `koanf:"username_ref"`
	PasswordRef           SecretRef `koanf:"password_ref"`
	ConnectTimeoutSeconds int       `koanf:"connect_timeout_seconds"`
	ReadTimeoutSeconds    int       `koanf:"read_timeout_seconds"`
	WriteTimeoutSeconds   int       `koanf:"write_timeout_seconds"`
}

// ControlPlaneLegacyForwardingVerification is the retired shape of the platform
// mail section. Nothing reads its values; it exists so a configuration still
// using control_plane.forwarding_verification is rejected with a rename
// instruction rather than silently losing its settings.
type ControlPlaneLegacyForwardingVerification struct {
	Enabled             bool                                  `koanf:"enabled"`
	ConfirmationBaseURL string                                `koanf:"confirmation_base_url"`
	SMTP                ControlPlaneLegacyForwardingVerifSMTP `koanf:"smtp"`
}

// ControlPlaneLegacyForwardingVerifSMTP is the retired SMTP block of the
// platform mail section.
type ControlPlaneLegacyForwardingVerifSMTP struct {
	Host                  string    `koanf:"host"`
	Port                  int       `koanf:"port"`
	TLSMode               string    `koanf:"tls_mode"`
	EHLOHostname          string    `koanf:"ehlo_hostname"`
	FromAddress           string    `koanf:"from_address"`
	Username              string    `koanf:"username"` // deprecated inline secret; rejected by Load.
	Password              string    `koanf:"password"` // deprecated inline secret; rejected by Load.
	UsernameRef           SecretRef `koanf:"username_ref"`
	PasswordRef           SecretRef `koanf:"password_ref"`
	ConnectTimeoutSeconds int       `koanf:"connect_timeout_seconds"`
	ReadTimeoutSeconds    int       `koanf:"read_timeout_seconds"`
	WriteTimeoutSeconds   int       `koanf:"write_timeout_seconds"`
}

// ControlPlaneRegistration configures public customer self-registration. The
// deploy-time Enabled flag is combined with the runtime kill-switch stored in
// the database, so either can pause new customer signups. Turnstile verifies
// the client challenge; its secret is resolved from a secret reference.
type ControlPlaneRegistration struct {
	Enabled                 bool      `koanf:"enabled"`
	AccountOrganizationID   string    `koanf:"account_organization_id"`
	TurnstileSecret         string    `koanf:"turnstile_secret"` // deprecated inline secret; rejected by Load.
	TurnstileSecretRef      SecretRef `koanf:"turnstile_secret_ref"`
	TurnstileVerifyURL      string    `koanf:"turnstile_verify_url"`
	TurnstileTimeoutSeconds int       `koanf:"turnstile_timeout_seconds"`
	RequestsPerMinute       float64   `koanf:"requests_per_minute"`
	Burst                   int       `koanf:"burst"`
}

// ControlPlaneDNS holds domain-onboarding DNS publication settings.
type ControlPlaneDNS struct {
	PlatformZone             string   `koanf:"platform_zone"`
	InboundSMTPHostname      string   `koanf:"inbound_smtp_hostname"`
	AuthorizedSendingSources []string `koanf:"authorized_sending_sources"`
	RecordTTLSeconds         int      `koanf:"record_ttl_seconds"`
}

// ControlPlaneAuth holds JWT verification settings for the control-plane API.
type ControlPlaneAuth struct {
	Enabled                   bool      `koanf:"enabled"`
	Issuer                    string    `koanf:"issuer"`
	Audiences                 []string  `koanf:"audiences"`
	InteractiveClientIDs      []string  `koanf:"interactive_client_ids"`
	JWKSURL                   string    `koanf:"jwks_url"`
	IntrospectionURL          string    `koanf:"introspection_url"`
	IntrospectionClientID     string    `koanf:"introspection_client_id"`
	IntrospectionClientSecret string    `koanf:"introspection_client_secret"` // deprecated inline secret; rejected by Load.
	IntrospectionSecretRef    SecretRef `koanf:"introspection_client_secret_ref"`
	AllowedAlgorithms         []string  `koanf:"allowed_algorithms"`
	ClockSkewSeconds          int       `koanf:"clock_skew_seconds"`
	RefreshIntervalSeconds    int       `koanf:"refresh_interval_seconds"`
	RefreshTimeoutSeconds     int       `koanf:"refresh_timeout_seconds"`
}

// ControlPlaneZitadel holds ZITADEL administrative settings for tenant
// organization provisioning.
type ControlPlaneZitadel struct {
	BaseURL          string    `koanf:"base_url"`
	AdminPAT         string    `koanf:"admin_pat"` // deprecated inline secret; rejected by Load.
	AdminPATRef      SecretRef `koanf:"admin_pat_ref"`
	MxRavenProjectID string    `koanf:"mxraven_project_id"`
	TenantRoleKeys   []string  `koanf:"tenant_role_keys"`
	TenantAdminRole  string    `koanf:"tenant_admin_role"`
	TimeoutSeconds   int       `koanf:"timeout_seconds"`
}

// Scheduler holds background worker settings.
type Scheduler struct {
	Identity SchedulerIdentity `koanf:"identity"`
	Workflow SchedulerWorkflow `koanf:"workflow"`
	Probes   SchedulerProbes   `koanf:"probes"`
}

// SchedulerIdentity controls tenant identity reconciliation cadence and pacing.
type SchedulerIdentity struct {
	ScanIntervalSeconds       int   `koanf:"scan_interval_seconds"`
	ReadyDriftIntervalSeconds int   `koanf:"ready_drift_interval_seconds"`
	ReadyDriftJitterSeconds   int   `koanf:"ready_drift_jitter_seconds"`
	ScanLimit                 int32 `koanf:"scan_limit"`
	MaxAttempts               int32 `koanf:"max_attempts"`
	ZitadelMinIntervalMS      int   `koanf:"zitadel_min_interval_ms"`
}

// SchedulerWorkflow controls durable workflow queue claim and retry behavior.
type SchedulerWorkflow struct {
	LeaseTimeoutSeconds int `koanf:"lease_timeout_seconds"`
}

// SchedulerProbes controls the scheduler's HTTP liveness/readiness endpoint.
type SchedulerProbes struct {
	Addr string `koanf:"addr"`
}

// ProbeServer controls an internal HTTP liveness/readiness endpoint.
type ProbeServer struct {
	Addr string `koanf:"addr"`
}

// PaddleBilling holds Paddle Billing API settings shared by billing services.
type PaddleBilling struct {
	Environment      string    `koanf:"environment"`
	APIKey           string    `koanf:"api_key"` // deprecated inline secret; rejected by Load.
	APIKeyRef        SecretRef `koanf:"api_key_ref"`
	WebhookSecret    string    `koanf:"webhook_secret"` // deprecated inline secret; rejected by Load.
	WebhookSecretRef SecretRef `koanf:"webhook_secret_ref"`
}

// BillingWorker controls periodic billable usage collection and aggregation.
type BillingWorker struct {
	Probes                     ProbeServer `koanf:"probes"`
	SnapshotIntervalSeconds    int         `koanf:"snapshot_interval_seconds"`
	AggregationIntervalSeconds int         `koanf:"aggregation_interval_seconds"`
	UsageEnforcementSeconds    int         `koanf:"usage_enforcement_interval_seconds"`
	SnapshotBatchSize          int32       `koanf:"snapshot_batch_size"`
	AggregationBatchSize       int32       `koanf:"aggregation_batch_size"`
	FinalSpoolRetentionSeconds int         `koanf:"final_spool_retention_seconds"`
}

// IsConfigured reports whether all fields required for the ZITADEL client are
// present.
func (cfg ControlPlaneZitadel) IsConfigured() bool {
	return cfg.BaseURL != "" && cfg.AdminPAT != "" && cfg.MxRavenProjectID != "" && len(cfg.TenantRoleKeys) > 0
}

// MessageSpool identifies the shared filesystem root that stores rendered
// outbound .eml files for downstream workers and the optional listener-local
// work root used for temporary session files.
type MessageSpool struct {
	RootPath     string `koanf:"root_path"`
	WorkRootPath string `koanf:"work_root_path"`
}

// SMTPEgress holds SMTP outbound worker settings. Each configured pool IP must
// either be host-owned or map to a host-owned bind address.
type SMTPEgress struct {
	NodeID                     string             `koanf:"node_id"`
	Probes                     ProbeServer        `koanf:"probes"`
	StreamName                 string             `koanf:"stream_name"`
	SubjectPrefix              string             `koanf:"subject_prefix"`
	SmarthostSubject           string             `koanf:"smarthost_subject"`
	ConsumeSmarthost           bool               `koanf:"consume_smarthost"`
	EHLOHostname               string             `koanf:"ehlo_hostname"`
	DirectMXPort               int                `koanf:"direct_mx_port"`
	MaxConcurrent              int                `koanf:"max_concurrent"`
	AckWaitSeconds             int                `koanf:"ack_wait_seconds"`
	ConnectTimeoutSeconds      int                `koanf:"connect_timeout_seconds"`
	ReadTimeoutSeconds         int                `koanf:"read_timeout_seconds"`
	WriteTimeoutSeconds        int                `koanf:"write_timeout_seconds"`
	ConnectionPoolSize         int                `koanf:"connection_pool_size"`
	MaxMessagesPerConnection   int                `koanf:"max_messages_per_connection"`
	MaxConnectionIdleSeconds   int                `koanf:"max_connection_idle_seconds"`
	BDATChunkBytes             int                `koanf:"bdat_chunk_bytes"`
	BurstWindowSeconds         int                `koanf:"burst_window_seconds"`
	MaxBurst                   int                `koanf:"max_burst"`
	StartTLSOpportunistic      bool               `koanf:"starttls_opportunistic"`
	ValidateHostOwnedSourceIPs bool               `koanf:"validate_host_owned_source_ips"`
	OwnedPools                 []SMTPEgressPool   `koanf:"owned_pools"`
	Retry                      SMTPEgressRetry    `koanf:"retry"`
	DestinationDefault         SMTPEgressThrottle `koanf:"destination_default"`
	Forwarding                 SMTPForwarding     `koanf:"forwarding"`
}

// SMTPForwarding configures the platform identity used when mxRaven forwards
// inbound mail. The same domain is used for ARC sealing and SRS reverse paths.
type SMTPForwarding struct {
	Domain string            `koanf:"domain"`
	ARC    SMTPForwardingARC `koanf:"arc"`
	DSN    SMTPForwardingDSN `koanf:"dsn"`
	SRS    HMACKeyRing       `koanf:"srs"`
}

// SMTPForwardingARC identifies the platform ARC key. PrivateKey is resolved
// from PrivateKeyRef and must never be supplied inline in settings YAML.
type SMTPForwardingARC struct {
	Selector      string    `koanf:"selector"`
	AuthServID    string    `koanf:"authserv_id"`
	PrivateKey    string    `koanf:"private_key"`
	PrivateKeyRef SecretRef `koanf:"private_key_ref"`
}

// SMTPForwardingDSN configures the platform DKIM identity used for locally
// generated delivery status notifications.
type SMTPForwardingDSN struct {
	Selector      string    `koanf:"selector"`
	PrivateKey    string    `koanf:"private_key"`
	PrivateKeyRef SecretRef `koanf:"private_key_ref"`
}

// SMTPEgressPool groups egress IPs and source bindings under one pool ID for
// reputation-aware delivery.
type SMTPEgressPool struct {
	PoolID         string                    `koanf:"pool_id"`
	IPs            []SMTPEgressIP            `koanf:"ips"`
	SourceBindings []SMTPEgressSourceBinding `koanf:"source_bindings"`
}

// SMTPEgressSourceBinding maps a public SMTP reputation identity to an address
// available in the worker's network namespace.
type SMTPEgressSourceBinding struct {
	PublicAddress string `koanf:"public_address"`
	BindAddress   string `koanf:"bind_address"`
}

// SMTPEgressIP configures one egress source address: warmup schedule,
// reputation ramp, and concurrency bound.
type SMTPEgressIP struct {
	Address               string  `koanf:"address"`
	WarmupStartedAtUTC    int64   `koanf:"warmup_started_at_utc"`
	WarmupStartRatePerDay float64 `koanf:"warmup_start_rate_per_day"`
	WarmupMaxRatePerDay   float64 `koanf:"warmup_max_rate_per_day"`
	WarmupDurationSeconds int64   `koanf:"warmup_duration_seconds"`
	MaxConcurrency        int     `koanf:"max_concurrency"`
}

// SMTPEgressRetry configures per-attempt backoff windows plus jitter for
// delivery retries.
type SMTPEgressRetry struct {
	Attempt1MinSeconds int `koanf:"attempt_1_min_seconds"`
	Attempt1MaxSeconds int `koanf:"attempt_1_max_seconds"`
	Attempt2MinSeconds int `koanf:"attempt_2_min_seconds"`
	Attempt2MaxSeconds int `koanf:"attempt_2_max_seconds"`
	Attempt3MinSeconds int `koanf:"attempt_3_min_seconds"`
	Attempt3MaxSeconds int `koanf:"attempt_3_max_seconds"`
	Attempt4MinSeconds int `koanf:"attempt_4_min_seconds"`
	Attempt4MaxSeconds int `koanf:"attempt_4_max_seconds"`
	Attempt5MinSeconds int `koanf:"attempt_5_min_seconds"`
	Attempt5MaxSeconds int `koanf:"attempt_5_max_seconds"`
	JitterPercent      int `koanf:"jitter_percent"`
}

// SMTPEgressThrottle configures token-bucket rate limits, burst, and
// concurrency for delivery, with optional adaptive throttling.
type SMTPEgressThrottle struct {
	RatePerSecond  float64                    `koanf:"rate_per_second"`
	Burst          int                        `koanf:"burst"`
	MaxConcurrency int                        `koanf:"max_concurrency"`
	Adaptive       SMTPEgressAdaptiveThrottle `koanf:"adaptive"`
}

// SMTPEgressAdaptiveThrottle adjusts delivery rates from recent outcomes:
// sampling window, minimum samples, floor multiplier, and recovery time.
type SMTPEgressAdaptiveThrottle struct {
	Enabled           bool    `koanf:"enabled"`
	WindowSeconds     int     `koanf:"window_seconds"`
	MinSamples        int     `koanf:"min_samples"`
	MinRateMultiplier float64 `koanf:"min_rate_multiplier"`
	RecoverySeconds   int     `koanf:"recovery_seconds"`
}

// MailNotify configures shared listener notification payload signing.
type MailNotify struct {
	RawMessageBaseURL string      `koanf:"raw_message_base_url"`
	TokenIssuer       string      `koanf:"token_issuer"`
	TokenAudience     string      `koanf:"token_audience"`
	TokenTTLSeconds   int         `koanf:"token_ttl_seconds"`
	Signing           HMACKeyRing `koanf:"signing"`
}

// S3Egress holds object storage side-effect worker settings.
type S3Egress struct {
	NodeID                  string          `koanf:"node_id"`
	Probes                  ProbeServer     `koanf:"probes"`
	StreamName              string          `koanf:"stream_name"`
	Subject                 string          `koanf:"subject"`
	MaxConcurrent           int             `koanf:"max_concurrent"`
	AckWaitSeconds          int             `koanf:"ack_wait_seconds"`
	RequestTimeoutSeconds   int             `koanf:"request_timeout_seconds"`
	MaxPayloadBytes         int64           `koanf:"max_payload_bytes"`
	PerBucketRatePerSecond  float64         `koanf:"per_bucket_rate_per_second"`
	PerBucketBurst          int             `koanf:"per_bucket_burst"`
	PerBucketMaxConcurrency int             `koanf:"per_bucket_max_concurrency"`
	Retry                   SMTPEgressRetry `koanf:"retry"`
}

// LedgerWriter consumes mail ledger events from JetStream and persists them to
// ClickHouse.
type LedgerWriter struct {
	NodeID               string      `koanf:"node_id"`
	Probes               ProbeServer `koanf:"probes"`
	StreamName           string      `koanf:"stream_name"`
	Subject              string      `koanf:"subject"`
	SubjectWildcard      string      `koanf:"subject_wildcard"`
	ConsumerName         string      `koanf:"consumer_name"`
	BatchSize            int         `koanf:"batch_size"`
	FlushIntervalMS      int         `koanf:"flush_interval_ms"`
	AckWaitSeconds       int         `koanf:"ack_wait_seconds"`
	MaxPending           int         `koanf:"max_pending"`
	InsertTimeoutSeconds int         `koanf:"insert_timeout_seconds"`
}

// AbuseControl consumes mail ledger events and periodically evaluates tenant
// abuse findings and outbound pause state.
type AbuseControl struct {
	NodeID                   string      `koanf:"node_id"`
	Probes                   ProbeServer `koanf:"probes"`
	StreamName               string      `koanf:"stream_name"`
	Subject                  string      `koanf:"subject"`
	SubjectWildcard          string      `koanf:"subject_wildcard"`
	ConsumerName             string      `koanf:"consumer_name"`
	AckWaitSeconds           int         `koanf:"ack_wait_seconds"`
	MaxPending               int         `koanf:"max_pending"`
	SweepIntervalSeconds     int         `koanf:"sweep_interval_seconds"`
	SweepLookbackSeconds     int         `koanf:"sweep_lookback_seconds"`
	SweepLimit               int32       `koanf:"sweep_limit"`
	EvaluationTimeoutSeconds int         `koanf:"evaluation_timeout_seconds"`
}

// OutboundScan consumes post-delivery scan requests, samples by tenant risk,
// scans delivered SMTP artifacts with Rspamd, and writes scan findings.
type OutboundScan struct {
	NodeID                    string      `koanf:"node_id"`
	Probes                    ProbeServer `koanf:"probes"`
	StreamName                string      `koanf:"stream_name"`
	Subject                   string      `koanf:"subject"`
	ConsumerName              string      `koanf:"consumer_name"`
	AckWaitSeconds            int         `koanf:"ack_wait_seconds"`
	MaxPending                int         `koanf:"max_pending"`
	MaxDeliver                int         `koanf:"max_deliver"`
	ScanTimeoutSeconds        int         `koanf:"scan_timeout_seconds"`
	MaxMessageBytes           int64       `koanf:"max_message_bytes"`
	SweepIntervalSeconds      int         `koanf:"sweep_interval_seconds"`
	FindingWindowSeconds      int         `koanf:"finding_window_seconds"`
	FindingMinScanned         int64       `koanf:"finding_min_scanned"`
	SpamRateHighThreshold     float64     `koanf:"spam_rate_high_threshold"`
	SpamRateCriticalThreshold float64     `koanf:"spam_rate_critical_threshold"`
	MalwareHighCount          int64       `koanf:"malware_high_count"`
	MalwareCriticalCount      int64       `koanf:"malware_critical_count"`
}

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

// HMACKeyRing holds the active key ID plus all verification keys for
// webhook and token signing. Secrets resolve from Vault at load time.
type HMACKeyRing struct {
	ActiveKID string    `koanf:"active_kid"`
	Keys      []HMACKey `koanf:"keys"`
}

// HMACKey is one signing key in a ring: its ID plus a Vault reference.
// Inline secrets are deprecated and rejected at load.
type HMACKey struct {
	KID       string    `koanf:"kid"`
	Secret    string    `koanf:"secret"` // deprecated inline secret; rejected by Load.
	SecretRef SecretRef `koanf:"secret_ref"`
}

// ScriptHTTP guards routing-script calls (mx.http) to registered endpoints.
// Loopback, private, link-local, multicast, unspecified, and reserved ranges
// are always refused; BlockedCIDRs adds ranges on top. AllowPrivateDestinations
// is for local development only and is rejected outside it. Timeouts and call
// budgets are compiled constants, not configuration.
type ScriptHTTP struct {
	AllowPrivateDestinations bool     `koanf:"allow_private_destinations"`
	BlockedCIDRs             []string `koanf:"blocked_cidrs"`
}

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

// Database holds connection parameters for the primary database.
// The DSN is resolved from DSNRef at service startup.
type Database struct {
	DSN             string    `koanf:"dsn"` // deprecated inline secret; rejected by Load.
	DSNRef          SecretRef `koanf:"dsn_ref"`
	MaxOpenConns    int       `koanf:"max_open_conns"`
	MaxIdleConns    int       `koanf:"max_idle_conns"`
	ConnMaxLifetime int       `koanf:"conn_max_lifetime_seconds"`
}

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

// ClickHouse holds connection parameters for analytics/evidence storage. The
// DSN is resolved from DSNRef at service startup.
type ClickHouse struct {
	DSN      string    `koanf:"dsn"` // deprecated inline secret; rejected by Load.
	DSNRef   SecretRef `koanf:"dsn_ref"`
	Database string    `koanf:"database"`
	// TLSCAFile is the CA bundle used to verify a secure ClickHouse endpoint.
	// The driver's DSN cannot carry a private CA, so a secure DSN whose server
	// certificate is not publicly trusted must name one here.
	TLSCAFile string `koanf:"tls_ca_file"`
}

var bootstrapDefaults = map[string]any{
	"env":              "development",
	"log_level":        "info",
	"vault.mount_path": "secret",
}

var appDefaults = map[string]any{
	"db.max_open_conns":                                                  25,
	"db.max_idle_conns":                                                  5,
	"db.conn_max_lifetime_seconds":                                       300,
	"clickhouse.database":                                                DefaultClickHouseDatabase,
	"etcd.endpoints":                                                     []string{"http://localhost:2379"},
	"etcd.dial_timeout_seconds":                                          5,
	"etcd.dns_path_prefix":                                               "/skydns",
	"nats.connect_timeout_seconds":                                       10,
	"message_spool.root_path":                                            DefaultMessageSpoolRoot,
	"message_spool.work_root_path":                                       DefaultMessageSpoolWorkRoot,
	"smtp_submission.domain":                                             "localhost",
	"smtp_submission.addr":                                               DefaultSMTPSubmissionAddr,
	"smtp_submission.probes.addr":                                        DefaultSMTPSubmissionProbeAddr,
	"smtp_submission.tls.secret_path":                                    DefaultSMTPSubmissionTLSSecretPath,
	"smtp_submission.tls.refresh_interval_seconds":                       DefaultSMTPTLSRefreshIntervalSeconds,
	"smtp_submission.source_abuse.enabled":                               true,
	"smtp_submission.source_abuse.backend":                               DefaultSMTPSubmissionSourceAbuseBackend,
	"smtp_submission.source_abuse.valkey.addresses":                      []string{DefaultSMTPSubmissionSourceAbuseValkeyAddress},
	"smtp_submission.source_abuse.valkey.key_prefix":                     DefaultSMTPSubmissionSourceAbuseValkeyKeyPrefix,
	"smtp_submission.source_abuse.valkey.connect_timeout_seconds":        DefaultSMTPSubmissionSourceAbuseValkeyConnect,
	"smtp_submission.source_abuse.session_rate_per_minute":               DefaultSMTPSubmissionSourceSessionRate,
	"smtp_submission.source_abuse.session_burst":                         DefaultSMTPSubmissionSourceSessionBurst,
	"smtp_submission.source_abuse.max_concurrent_sessions":               DefaultSMTPSubmissionSourceMaxConcurrency,
	"smtp_submission.source_abuse.failed_auth_rate_per_minute":           DefaultSMTPSubmissionFailedAuthRate,
	"smtp_submission.source_abuse.failed_auth_burst":                     DefaultSMTPSubmissionFailedAuthBurst,
	"smtp_submission.source_abuse.auth_lockout_seconds":                  DefaultSMTPSubmissionAuthLockoutSeconds,
	"nats_auth_callout.account":                                          DefaultNATSAuthCalloutAccount,
	"nats_auth_callout.probes.addr":                                      DefaultNATSAuthCalloutProbeAddr,
	"nats_auth_callout.jwt_lifetime_seconds":                             DefaultNATSAuthCalloutJWTLifetimeSeconds,
	"nats_auth_callout.cache_ttl_seconds":                                DefaultNATSAuthCalloutCacheTTLSeconds,
	"nats_auth_callout.cache_entries":                                    DefaultNATSAuthCalloutCacheEntries,
	"nats_auth_callout.failed_auth.rate_per_minute":                      DefaultSMTPSubmissionFailedAuthRate,
	"nats_auth_callout.failed_auth.burst":                                DefaultSMTPSubmissionFailedAuthBurst,
	"nats_auth_callout.failed_auth.lockout_seconds":                      DefaultSMTPSubmissionAuthLockoutSeconds,
	"nats_auth_callout.valkey.addresses":                                 []string{DefaultSMTPSubmissionSourceAbuseValkeyAddress},
	"nats_auth_callout.valkey.key_prefix":                                DefaultNATSAuthCalloutValkeyKeyPrefix,
	"nats_auth_callout.valkey.hash_tag":                                  DefaultNATSAuthCalloutValkeyHashTag,
	"nats_auth_callout.valkey.connect_timeout_seconds":                   DefaultSMTPSubmissionSourceAbuseValkeyConnect,
	"smtp_submission.source_abuse.reservation_ttl_seconds":               DefaultSMTPSubmissionSourceReservationTTL,
	"smtp_submission.reputation_throttle.enabled":                        false,
	"smtp_submission.header_fixups.enabled":                              true,
	"smtp_submission.reputation_throttle.backend":                        DefaultSMTPSubmissionThrottleBackend,
	"smtp_submission.reputation_throttle.valkey.addresses":               []string{DefaultSMTPSubmissionThrottleValkeyAddress},
	"smtp_submission.reputation_throttle.valkey.key_prefix":              DefaultSMTPSubmissionThrottleValkeyKeyPrefix,
	"smtp_submission.reputation_throttle.valkey.connect_timeout_seconds": DefaultSMTPSubmissionThrottleValkeyConnect,
	"smtp_submission.reputation_throttle.reservation_ttl_seconds":        DefaultSMTPSubmissionThrottleReservationTTL,
	"smtp_mta.domain":                                                    "localhost",
	"smtp_mta.addr":                                                      DefaultSMTPMTAAddr,
	"smtp_mta.probes.addr":                                               DefaultSMTPMTAProbeAddr,
	"smtp_mta.tls.secret_path":                                           DefaultSMTPMTATLSSecretPath,
	"smtp_mta.tls.refresh_interval_seconds":                              DefaultSMTPTLSRefreshIntervalSeconds,
	"smtp_mta.rate_limits.enabled":                                       true,
	"smtp_mta.rate_limits.backend":                                       DefaultSMTPMTARateLimitBackend,
	"smtp_mta.rate_limits.valkey.addresses":                              []string{DefaultSMTPMTARateLimitValkeyAddress},
	"smtp_mta.rate_limits.valkey.key_prefix":                             DefaultSMTPMTARateLimitValkeyKeyPrefix,
	"smtp_mta.rate_limits.valkey.connect_timeout_seconds":                DefaultSMTPMTARateLimitValkeyConnectTimeout,
	"smtp_mta.rate_limits.default_policy.message_rate_per_minute":        DefaultSMTPMTARateLimitMessageRatePerMinute,
	"smtp_mta.rate_limits.default_policy.recipient_rate_per_minute":      DefaultSMTPMTARateLimitRecipientRatePerMinute,
	"smtp_mta.rate_limits.default_policy.task_rate_per_minute":           DefaultSMTPMTARateLimitTaskRatePerMinute,
	"smtp_mta.rate_limits.default_policy.burst":                          DefaultSMTPMTARateLimitBurst,
	"smtp_mta.rate_limits.default_policy.max_concurrency":                DefaultSMTPMTARateLimitMaxConcurrency,
	"smtp_mta.rate_limits.auto_reply.enabled":                            true,
	"smtp_mta.rate_limits.auto_reply.tenant_rate_per_minute":             DefaultSMTPMTAAutoReplyTenantRatePerMinute,
	"smtp_mta.rate_limits.auto_reply.template_rate_per_minute":           DefaultSMTPMTAAutoReplyTemplateRatePerMinute,
	"smtp_mta.rate_limits.auto_reply.sender_rate_per_minute":             DefaultSMTPMTAAutoReplySenderRatePerMinute,
	"smtp_mta.rate_limits.auto_reply.burst":                              DefaultSMTPMTAAutoReplyBurst,
	"smtp_mta.rate_limits.auto_reply.recipient_cooldown_seconds":         DefaultSMTPMTAAutoReplyRecipientCooldownSeconds,
	"smtp_mta.rate_limits.source.session_rate_per_minute":                DefaultSMTPMTASourceSessionRatePerMinute,
	"smtp_mta.rate_limits.source.recipient_rate_per_minute":              DefaultSMTPMTASourceRecipientRatePerMinute,
	"smtp_mta.rate_limits.source.data_rate_per_minute":                   DefaultSMTPMTASourceDataRatePerMinute,
	"smtp_mta.rate_limits.source.invalid_recipient_rate_per_minute":      DefaultSMTPMTASourceInvalidRatePerMinute,
	"smtp_mta.rate_limits.source.burst":                                  DefaultSMTPMTASourceBurst,
	"smtp_mta.rate_limits.source.invalid_recipient_burst":                DefaultSMTPMTASourceInvalidBurst,
	"smtp_mta.rate_limits.source.max_concurrency":                        DefaultSMTPMTASourceMaxConcurrency,
	"smtp_mta.rate_limits.max_concurrent_sessions":                       DefaultSMTPMTAMaxConcurrentSessions,
	"smtp_mta.rate_limits.max_concurrent_data":                           DefaultSMTPMTAMaxConcurrentData,
	"smtp_mta.rate_limits.max_recipients_per_message":                    DefaultSMTPMTAMaxRecipientsPerMessage,
	"smtp_mta.rate_limits.max_message_bytes":                             int64(DefaultSMTPMTAMaxMessageBytes),
	"smtp_mta.rate_limits.reservation_ttl_seconds":                       DefaultSMTPMTAReservationTTLSeconds,
	"smtp_mta.rate_limits.policy_cache_ttl_seconds":                      DefaultSMTPMTAPolicyCacheTTLSeconds,
	"smtp_egress.stream_name":                                            DefaultSMTPEgressStreamName,
	"smtp_egress.probes.addr":                                            DefaultSMTPEgressProbeAddr,
	"smtp_egress.subject_prefix":                                         DefaultSMTPEgressSubjectPrefix,
	"smtp_egress.smarthost_subject":                                      DefaultSMTPEgressSmarthostSubject,
	"smtp_egress.consume_smarthost":                                      true,
	"smtp_egress.ehlo_hostname":                                          DefaultSMTPEgressEHLOHostname,
	"smtp_egress.direct_mx_port":                                         25,
	"smtp_egress.max_concurrent":                                         16,
	"smtp_egress.ack_wait_seconds":                                       900,
	"smtp_egress.connect_timeout_seconds":                                30,
	"smtp_egress.read_timeout_seconds":                                   300,
	"smtp_egress.write_timeout_seconds":                                  300,
	"smtp_egress.connection_pool_size":                                   5,
	"smtp_egress.max_messages_per_connection":                            100,
	"smtp_egress.max_connection_idle_seconds":                            300,
	"smtp_egress.bdat_chunk_bytes":                                       65536,
	"smtp_egress.burst_window_seconds":                                   300,
	"smtp_egress.max_burst":                                              100,
	"smtp_egress.starttls_opportunistic":                                 true,
	"smtp_egress.validate_host_owned_source_ips":                         true,
	"smtp_egress.retry.attempt_1_min_seconds":                            30,
	"smtp_egress.retry.attempt_1_max_seconds":                            120,
	"smtp_egress.retry.attempt_2_min_seconds":                            120,
	"smtp_egress.retry.attempt_2_max_seconds":                            300,
	"smtp_egress.retry.attempt_3_min_seconds":                            300,
	"smtp_egress.retry.attempt_3_max_seconds":                            900,
	"smtp_egress.retry.attempt_4_min_seconds":                            900,
	"smtp_egress.retry.attempt_4_max_seconds":                            2700,
	"smtp_egress.retry.attempt_5_min_seconds":                            2700,
	"smtp_egress.retry.attempt_5_max_seconds":                            7200,
	"smtp_egress.retry.jitter_percent":                                   20,
	"smtp_egress.destination_default.rate_per_second":                    1.0,
	"smtp_egress.destination_default.burst":                              5,
	"smtp_egress.destination_default.max_concurrency":                    2,
	"smtp_egress.destination_default.adaptive.enabled":                   true,
	"smtp_egress.destination_default.adaptive.window_seconds":            DefaultSMTPEgressAdaptiveWindow,
	"smtp_egress.destination_default.adaptive.min_samples":               DefaultSMTPEgressAdaptiveMinSamples,
	"smtp_egress.destination_default.adaptive.min_rate_multiplier":       DefaultSMTPEgressAdaptiveMinRate,
	"smtp_egress.destination_default.adaptive.recovery_seconds":          DefaultSMTPEgressAdaptiveRecovery,
	"mail_notify.token_issuer":                                           DefaultMailNotifyTokenIssuer,
	"mail_notify.token_audience":                                         DefaultRawMessageTokenAudience,
	"mail_notify.token_ttl_seconds":                                      DefaultMailNotifyTokenTTLSeconds,
	"s3_egress.stream_name":                                              DefaultS3EgressStreamName,
	"s3_egress.probes.addr":                                              DefaultS3EgressProbeAddr,
	"s3_egress.subject":                                                  DefaultS3EgressSubject,
	"s3_egress.max_concurrent":                                           16,
	"s3_egress.ack_wait_seconds":                                         120,
	"s3_egress.request_timeout_seconds":                                  60,
	"s3_egress.max_payload_bytes":                                        DefaultS3EgressMaxPayloadBytes,
	"s3_egress.per_bucket_rate_per_second":                               DefaultS3PerBucketRate,
	"s3_egress.per_bucket_burst":                                         DefaultS3PerBucketBurst,
	"s3_egress.per_bucket_max_concurrency":                               DefaultS3PerBucketConcurrency,
	"s3_egress.retry.attempt_1_min_seconds":                              30,
	"s3_egress.retry.attempt_1_max_seconds":                              120,
	"s3_egress.retry.attempt_2_min_seconds":                              120,
	"s3_egress.retry.attempt_2_max_seconds":                              300,
	"s3_egress.retry.attempt_3_min_seconds":                              300,
	"s3_egress.retry.attempt_3_max_seconds":                              900,
	"s3_egress.retry.attempt_4_min_seconds":                              900,
	"s3_egress.retry.attempt_4_max_seconds":                              2700,
	"s3_egress.retry.attempt_5_min_seconds":                              2700,
	"s3_egress.retry.attempt_5_max_seconds":                              7200,
	"s3_egress.retry.jitter_percent":                                     20,
	"ledger_writer.stream_name":                                          DefaultLedgerWriterStreamName,
	"ledger_writer.probes.addr":                                          DefaultLedgerWriterProbeAddr,
	"ledger_writer.subject":                                              DefaultLedgerWriterSubject,
	"ledger_writer.subject_wildcard":                                     DefaultLedgerWriterSubjectWildcard,
	"ledger_writer.consumer_name":                                        DefaultLedgerWriterConsumerName,
	"ledger_writer.batch_size":                                           DefaultLedgerWriterBatchSize,
	"ledger_writer.flush_interval_ms":                                    DefaultLedgerWriterFlushIntervalMS,
	"ledger_writer.ack_wait_seconds":                                     DefaultLedgerWriterAckWaitSeconds,
	"ledger_writer.max_pending":                                          DefaultLedgerWriterMaxPending,
	"ledger_writer.insert_timeout_seconds":                               DefaultLedgerWriterInsertTimeout,
	"abuse_control.probes.addr":                                          DefaultAbuseControlProbeAddr,
	"abuse_control.stream_name":                                          DefaultLedgerWriterStreamName,
	"abuse_control.subject":                                              DefaultLedgerWriterSubject,
	"abuse_control.subject_wildcard":                                     DefaultLedgerWriterSubjectWildcard,
	"abuse_control.consumer_name":                                        DefaultAbuseControlConsumerName,
	"abuse_control.ack_wait_seconds":                                     DefaultAbuseControlAckWaitSeconds,
	"abuse_control.max_pending":                                          DefaultAbuseControlMaxPending,
	"abuse_control.sweep_interval_seconds":                               DefaultAbuseControlSweepIntervalSeconds,
	"abuse_control.sweep_lookback_seconds":                               DefaultAbuseControlSweepLookbackSeconds,
	"abuse_control.sweep_limit":                                          DefaultAbuseControlSweepLimit,
	"abuse_control.evaluation_timeout_seconds":                           DefaultAbuseControlEvaluationTimeoutSeconds,
	"paddle.environment":                                                 "sandbox",
	"billing_worker.probes.addr":                                         DefaultBillingWorkerProbeAddr,
	"billing_worker.snapshot_interval_seconds":                           DefaultBillingWorkerSnapshotIntervalSeconds,
	"billing_worker.aggregation_interval_seconds":                        DefaultBillingWorkerAggregationIntervalSeconds,
	"billing_worker.usage_enforcement_interval_seconds":                  DefaultBillingWorkerUsageEnforcementSeconds,
	"billing_worker.snapshot_batch_size":                                 DefaultBillingWorkerSnapshotBatchSize,
	"billing_worker.aggregation_batch_size":                              DefaultBillingWorkerAggregationBatchSize,
	"billing_worker.final_spool_retention_seconds":                       DefaultBillingWorkerFinalSpoolRetentionSeconds,
	"outbound_scan.probes.addr":                                          DefaultOutboundScanProbeAddr,
	"outbound_scan.stream_name":                                          DefaultOutboundScanStreamName,
	"outbound_scan.subject":                                              DefaultOutboundScanSubject,
	"outbound_scan.consumer_name":                                        DefaultOutboundScanConsumerName,
	"outbound_scan.ack_wait_seconds":                                     DefaultOutboundScanAckWaitSeconds,
	"outbound_scan.max_pending":                                          DefaultOutboundScanMaxPending,
	"outbound_scan.max_deliver":                                          DefaultOutboundScanMaxDeliver,
	"outbound_scan.scan_timeout_seconds":                                 DefaultRspamdTimeoutSeconds,
	"outbound_scan.max_message_bytes":                                    int64(DefaultOutboundScanMaxMessageBytes),
	"outbound_scan.sweep_interval_seconds":                               DefaultOutboundScanSweepIntervalSeconds,
	"outbound_scan.finding_window_seconds":                               DefaultOutboundScanFindingWindowSeconds,
	"outbound_scan.finding_min_scanned":                                  int64(DefaultOutboundScanFindingMinScanned),
	"outbound_scan.spam_rate_high_threshold":                             DefaultOutboundScanSpamRateHighThreshold,
	"outbound_scan.spam_rate_critical_threshold":                         DefaultOutboundScanSpamRateCriticalThreshold,
	"outbound_scan.malware_high_count":                                   int64(DefaultOutboundScanMalwareHighCount),
	"outbound_scan.malware_critical_count":                               int64(DefaultOutboundScanMalwareCriticalCount),
	"raw_message.addr":                                                   DefaultRawMessageAddr,
	"raw_message.read_timeout_seconds":                                   DefaultRawMessageReadTimeout,
	"raw_message.write_timeout_seconds":                                  DefaultRawMessageWriteTimeout,
	"raw_message.shutdown_timeout_seconds":                               DefaultRawMessageShutdownTimeout,
	"raw_message.token_issuer":                                           DefaultRawMessageTokenIssuer,
	"raw_message.token_audience":                                         DefaultRawMessageTokenAudience,
	"raw_message.max_payload_bytes":                                      DefaultRawMessageMaxPayloadBytes,
	"smtp_feedback.addr":                                                 DefaultSMTPFeedbackAddr,
	"smtp_feedback.read_timeout_seconds":                                 DefaultSMTPFeedbackReadTimeout,
	"smtp_feedback.write_timeout_seconds":                                DefaultSMTPFeedbackWriteTimeout,
	"smtp_feedback.shutdown_timeout_seconds":                             DefaultSMTPFeedbackShutdownTimeout,
	"smtp_feedback.stream_name":                                          DefaultSMTPFeedbackStreamName,
	"smtp_feedback.subject":                                              DefaultSMTPFeedbackSubject,
	"smtp_feedback.raw_subject":                                          DefaultSMTPFeedbackRawSubject,
	"smtp_feedback.consumer_name":                                        DefaultSMTPFeedbackConsumerName,
	"smtp_feedback.raw_consumer_name":                                    DefaultSMTPFeedbackRawConsumerName,
	"smtp_feedback.ack_wait_seconds":                                     DefaultSMTPFeedbackAckWaitSeconds,
	"smtp_feedback.max_pending":                                          DefaultSMTPFeedbackMaxPending,
	"smtp_feedback.max_report_bytes":                                     DefaultSMTPFeedbackMaxReportBytes,
	"smtp_feedback.one_click.token_issuer":                               DefaultSMTPFeedbackTokenIssuer,
	"smtp_feedback.one_click.token_audience":                             DefaultSMTPFeedbackTokenAudience,
	"smtp_feedback.one_click.token_ttl_seconds":                          DefaultSMTPFeedbackTokenTTL,
	"smtp_feedback.one_click.forward_timeout_seconds":                    DefaultSMTPFeedbackForwardTimeout,
	"smtp_feedback.global_suppression.distinct_tenant_threshold":         DefaultSMTPFeedbackGlobalThreshold,
	"smtp_feedback.global_suppression.window_days":                       DefaultSMTPFeedbackGlobalWindowDays,
	"smtp_feedback.learning.pre_auth_rate_per_minute":                    DefaultSMTPFeedbackLearningPreAuthRatePerMinute,
	"smtp_feedback.learning.pre_auth_burst":                              DefaultSMTPFeedbackLearningPreAuthBurst,
	"smtp_feedback.learning.tenant_rate_per_minute":                      DefaultSMTPFeedbackLearningTenantRatePerMinute,
	"smtp_feedback.learning.tenant_burst":                                DefaultSMTPFeedbackLearningTenantBurst,
	"smtp_feedback.learning.max_concurrency":                             DefaultSMTPFeedbackLearningMaxConcurrency,
	"rspamd.enabled":                                                     false,
	"rspamd.addr":                                                        DefaultRspamdAddr,
	"rspamd.controller_addr":                                             DefaultRspamdControllerAddr,
	"rspamd.timeout_seconds":                                             DefaultRspamdTimeoutSeconds,
	"control_plane.addr":                                                 DefaultControlPlaneAddr,
	"control_plane.rate_limits.backend":                                  DefaultControlPlaneRateLimitBackend,
	"control_plane.rate_limits.valkey.addresses":                         []string{DefaultControlPlaneRateLimitValkeyAddress},
	"control_plane.rate_limits.valkey.key_prefix":                        DefaultControlPlaneRateLimitValkeyKeyPrefix,
	"control_plane.rate_limits.valkey.connect_timeout_seconds":           DefaultControlPlaneRateLimitValkeyConnect,
	"control_plane.dns.platform_zone":                                    "corbie.mx",
	"control_plane.dns.record_ttl_seconds":                               300,
	"control_plane.auth.allowed_algorithms":                              []string{"RS256"},
	"control_plane.auth.clock_skew_seconds":                              DefaultControlPlaneAuthClockSkew,
	"control_plane.auth.refresh_interval_seconds":                        DefaultControlPlaneJWKSRefresh,
	"control_plane.auth.refresh_timeout_seconds":                         DefaultControlPlaneJWKSFetch,
	"control_plane.zitadel.timeout_seconds":                              DefaultZitadelAdminTimeout,
	"control_plane.zitadel.tenant_admin_role":                            "ORG_MXRAVEN_TENANT_USER_ADMIN",
	"control_plane.registration.turnstile_verify_url":                    DefaultControlPlaneTurnstileVerifyURL,
	"control_plane.registration.turnstile_timeout_seconds":               DefaultControlPlaneTurnstileTimeout,
	"control_plane.registration.requests_per_minute":                     DefaultControlPlaneRegistrationPerMinute,
	"control_plane.registration.burst":                                   DefaultControlPlaneRegistrationBurst,
	"scheduler.identity.scan_interval_seconds":                           DefaultSchedulerIdentityScan,
	"scheduler.identity.ready_drift_interval_seconds":                    DefaultSchedulerIdentityDrift,
	"scheduler.identity.ready_drift_jitter_seconds":                      DefaultSchedulerIdentityJitter,
	"scheduler.identity.scan_limit":                                      DefaultSchedulerIdentityScanLimit,
	"scheduler.identity.max_attempts":                                    DefaultSchedulerIdentityAttempts,
	"scheduler.identity.zitadel_min_interval_ms":                         DefaultSchedulerIdentityZitadelMS,
	"scheduler.workflow.lease_timeout_seconds":                           DefaultSchedulerWorkflowLease,
	"scheduler.probes.addr":                                              DefaultSchedulerProbeAddr,
}

// LoadBootstrap reads environment variables to build the minimum config needed
// to start the application. It is exported so services can inspect boot-time
// values (e.g. to label metrics with service_name) without a full Load call.
func LoadBootstrap() (*Bootstrap, error) {
	k := koanf.New(".")

	if err := k.Load(confmap.Provider(bootstrapDefaults, "."), nil); err != nil {
		return nil, fmt.Errorf("config: bootstrap defaults: %w", err)
	}

	// APP_ENV → env, APP_SERVICE_NAME → service_name, APP_LOG_LEVEL → log_level
	if err := k.Load(env.Provider("APP_", ".", func(s string) string {
		return strings.ToLower(strings.TrimPrefix(s, "APP_"))
	}), nil); err != nil {
		return nil, fmt.Errorf("config: APP_* env vars: %w", err)
	}

	// Load Vault-specific env vars explicitly; VAULT_ADDR and VAULT_TOKEN are
	// intentionally left for the Vault SDK to consume natively.
	vaultEnv := map[string]any{}
	for _, pair := range []struct{ envKey, cfgKey string }{
		{"VAULT_ROLE_ID", "vault.role_id"},
		{"VAULT_SECRET_ID", "vault.secret_id"},
		{"VAULT_MOUNT_PATH", "vault.mount_path"},
		{"VAULT_RENEW_INCREMENT_SECONDS", "vault.renew_increment_seconds"},
	} {
		if v := os.Getenv(pair.envKey); v != "" {
			vaultEnv[pair.cfgKey] = v
		}
	}
	if len(vaultEnv) > 0 {
		if err := k.Load(confmap.Provider(vaultEnv, "."), nil); err != nil {
			return nil, fmt.Errorf("config: VAULT_* env vars: %w", err)
		}
	}

	var b Bootstrap
	if err := k.Unmarshal("", &b); err != nil {
		return nil, fmt.Errorf("config: unmarshalling bootstrap: %w", err)
	}
	return &b, nil
}

// Load returns application settings without resolving sensitive values.
//
// APP_CONFIG_FILE can point to a YAML file in any environment. For development,
// the default file remains config.local.yaml and missing files are ignored for
// convenience. Sensitive values must be expressed as SecretRef values and
// resolved explicitly through a SecretProvider by the service that needs them.
//
// APP_CONFIG_OVERLAY_FILE optionally names a second YAML file loaded on top of
// the first. It exists so that replicas of one service that differ only in a
// small section (the smtp-egress workers, each owning one pool under its own
// node_id) can share the base config and override just that section, rather than
// duplicating the whole file per replica. It is required to exist when set.
//
// Pass "" for localFile to use APP_CONFIG_FILE or the development default.
func Load(ctx context.Context, localFile string) (*App, error) {
	_ = ctx
	k, boot, err := loadLayers(localFile, appDefaults)
	if err != nil {
		return nil, err
	}

	if k.Exists("control_plane.forwarding_verification") {
		return nil, fmt.Errorf("config: control_plane.forwarding_verification was renamed to control_plane.platform_mail; move enabled, confirmation_base_url, and the smtp block there, and move smtp.from_address up to from_address")
	}

	var cfg App
	if err := k.Unmarshal("", &cfg); err != nil {
		return nil, fmt.Errorf("config: unmarshalling: %w", err)
	}
	if err := rejectInlineSecrets(cfg); err != nil {
		return nil, err
	}
	if cfg.ScriptHTTP.AllowPrivateDestinations && boot.Env != "development" {
		return nil, fmt.Errorf("config: script_http.allow_private_destinations is only valid in development")
	}
	return &cfg, nil
}

// loadLayers reads the configuration in precedence order: the given defaults, the values the
// bootstrap phase resolved, the config file, and the overlay file.
func loadLayers(localFile string, defaults map[string]any) (*koanf.Koanf, *Bootstrap, error) {
	boot, err := LoadBootstrap()
	if err != nil {
		return nil, nil, err
	}

	k := koanf.New(".")

	if err := k.Load(confmap.Provider(defaults, "."), nil); err != nil {
		return nil, nil, fmt.Errorf("config: app defaults: %w", err)
	}

	// Carry bootstrap values forward so App reflects what was resolved at boot time.
	if err := k.Load(confmap.Provider(map[string]any{
		"env":          boot.Env,
		"service_name": boot.ServiceName,
		"log_level":    boot.LogLevel,
	}, "."), nil); err != nil {
		return nil, nil, fmt.Errorf("config: carrying bootstrap values: %w", err)
	}

	configFile := localFile
	if configFile == "" {
		configFile = strings.TrimSpace(boot.ConfigFile)
	}
	if configFile == "" && boot.Env == "development" {
		configFile = "config.local.yaml"
	}
	if configFile != "" {
		if err := loadConfigFile(k, configFile, boot.Env == "development"); err != nil {
			return nil, nil, err
		}
	}
	if overlayFile := strings.TrimSpace(boot.ConfigOverlayFile); overlayFile != "" {
		if err := loadConfigFile(k, overlayFile, false); err != nil {
			return nil, nil, err
		}
	}
	return k, boot, nil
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

	return cfg, nil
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

	cfg.Valkey.Username = strings.TrimSpace(cfg.Valkey.Username)
	cfg.Valkey.Password = strings.TrimSpace(cfg.Valkey.Password)
	cfg.Valkey.TLSCAFile = strings.TrimSpace(cfg.Valkey.TLSCAFile)
	cfg.Valkey.TLSServerName = strings.TrimSpace(cfg.Valkey.TLSServerName)
	cfg.Valkey.KeyPrefix = strings.Trim(strings.TrimSpace(cfg.Valkey.KeyPrefix), ":")
	if cfg.Valkey.KeyPrefix == "" {
		cfg.Valkey.KeyPrefix = DefaultSMTPSubmissionSourceAbuseValkeyKeyPrefix
	}
	if cfg.Valkey.ConnectTimeoutSeconds < 0 {
		return cfg, fmt.Errorf("smtp_submission.source_abuse.valkey.connect_timeout_seconds must be non-negative")
	}
	if cfg.Valkey.ConnectTimeoutSeconds == 0 {
		cfg.Valkey.ConnectTimeoutSeconds = DefaultSMTPSubmissionSourceAbuseValkeyConnect
	}
	for i, address := range cfg.Valkey.Addresses {
		cfg.Valkey.Addresses[i] = strings.TrimSpace(address)
	}
	cfg.Valkey.Addresses = nonEmptyStrings(cfg.Valkey.Addresses)
	if cfg.Backend == "valkey" && len(cfg.Valkey.Addresses) == 0 {
		cfg.Valkey.Addresses = []string{DefaultSMTPSubmissionSourceAbuseValkeyAddress}
	}
	if cfg.Valkey.DB < 0 {
		return cfg, fmt.Errorf("smtp_submission.source_abuse.valkey.db must be non-negative")
	}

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

	cfg.Valkey.Username = strings.TrimSpace(cfg.Valkey.Username)
	cfg.Valkey.Password = strings.TrimSpace(cfg.Valkey.Password)
	cfg.Valkey.TLSCAFile = strings.TrimSpace(cfg.Valkey.TLSCAFile)
	cfg.Valkey.TLSServerName = strings.TrimSpace(cfg.Valkey.TLSServerName)
	cfg.Valkey.KeyPrefix = strings.Trim(strings.TrimSpace(cfg.Valkey.KeyPrefix), ":")
	if cfg.Valkey.KeyPrefix == "" {
		cfg.Valkey.KeyPrefix = DefaultSMTPMTARateLimitValkeyKeyPrefix
	}
	if cfg.Valkey.ConnectTimeoutSeconds < 0 {
		return cfg, fmt.Errorf("smtp_mta.rate_limits.valkey.connect_timeout_seconds must be non-negative")
	}
	if cfg.Valkey.ConnectTimeoutSeconds == 0 {
		cfg.Valkey.ConnectTimeoutSeconds = DefaultSMTPMTARateLimitValkeyConnectTimeout
	}
	for i, address := range cfg.Valkey.Addresses {
		cfg.Valkey.Addresses[i] = strings.TrimSpace(address)
	}
	cfg.Valkey.Addresses = nonEmptyStrings(cfg.Valkey.Addresses)
	if cfg.Backend == "valkey" && len(cfg.Valkey.Addresses) == 0 {
		cfg.Valkey.Addresses = []string{DefaultSMTPMTARateLimitValkeyAddress}
	}
	if cfg.Valkey.DB < 0 {
		return cfg, fmt.Errorf("smtp_mta.rate_limits.valkey.db must be non-negative")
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

func nonEmptyStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := values[:0]
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			out = append(out, value)
		}
	}
	return out
}

// ResolveSMTPEgress normalizes and validates outbound SMTP worker settings.
func ResolveSMTPEgress(cfg SMTPEgress) (SMTPEgress, error) {
	cfg.NodeID = strings.TrimSpace(cfg.NodeID)
	cfg.Probes.Addr = strings.TrimSpace(cfg.Probes.Addr)
	cfg.StreamName = strings.TrimSpace(cfg.StreamName)
	cfg.SubjectPrefix = strings.TrimSpace(cfg.SubjectPrefix)
	cfg.SmarthostSubject = strings.TrimSpace(cfg.SmarthostSubject)
	cfg.EHLOHostname = strings.TrimSpace(cfg.EHLOHostname)
	cfg.Forwarding.Domain = strings.ToLower(strings.Trim(strings.TrimSpace(cfg.Forwarding.Domain), "."))
	cfg.Forwarding.ARC.Selector = strings.TrimSpace(cfg.Forwarding.ARC.Selector)
	cfg.Forwarding.DSN.Selector = strings.TrimSpace(cfg.Forwarding.DSN.Selector)
	cfg.Forwarding.ARC.AuthServID = strings.ToLower(strings.Trim(strings.TrimSpace(cfg.Forwarding.ARC.AuthServID), "."))

	if cfg.NodeID == "" {
		hostname, _ := os.Hostname()
		cfg.NodeID = strings.TrimSpace(hostname)
	}
	if cfg.NodeID == "" {
		return cfg, fmt.Errorf("smtp_egress.node_id must not be empty")
	}
	if cfg.Probes.Addr == "" {
		cfg.Probes.Addr = DefaultSMTPEgressProbeAddr
	}
	if cfg.StreamName == "" {
		cfg.StreamName = DefaultSMTPEgressStreamName
	}
	if cfg.SubjectPrefix == "" {
		cfg.SubjectPrefix = DefaultSMTPEgressSubjectPrefix
	}
	if cfg.SmarthostSubject == "" {
		cfg.SmarthostSubject = DefaultSMTPEgressSmarthostSubject
	}
	if cfg.EHLOHostname == "" {
		cfg.EHLOHostname = DefaultSMTPEgressEHLOHostname
	}
	if cfg.Forwarding.Domain == "" {
		return cfg, fmt.Errorf("smtp_egress.forwarding.domain must not be empty")
	}
	if cfg.Forwarding.ARC.Selector == "" {
		return cfg, fmt.Errorf("smtp_egress.forwarding.arc.selector must not be empty")
	}
	if cfg.Forwarding.ARC.AuthServID == "" {
		cfg.Forwarding.ARC.AuthServID = cfg.Forwarding.Domain
	}
	if cfg.Forwarding.DSN.Selector == "" {
		return cfg, fmt.Errorf("smtp_egress.forwarding.dsn.selector must not be empty")
	}
	if strings.TrimSpace(cfg.Forwarding.DSN.PrivateKey) == "" {
		return cfg, fmt.Errorf("smtp_egress.forwarding.dsn.private_key must not be empty after secret resolution")
	}
	if strings.TrimSpace(cfg.Forwarding.ARC.PrivateKey) == "" {
		return cfg, fmt.Errorf("smtp_egress.forwarding.arc.private_key must not be empty after secret resolution")
	}
	cfg.Forwarding.SRS.ActiveKID = strings.TrimSpace(cfg.Forwarding.SRS.ActiveKID)
	for i := range cfg.Forwarding.SRS.Keys {
		cfg.Forwarding.SRS.Keys[i].KID = strings.TrimSpace(cfg.Forwarding.SRS.Keys[i].KID)
	}
	if err := validateHMACSigning("", "smtp_egress.forwarding.srs", cfg.Forwarding.SRS); err != nil {
		return cfg, err
	}
	if cfg.DirectMXPort <= 0 || cfg.DirectMXPort > 65535 {
		return cfg, fmt.Errorf("smtp_egress.direct_mx_port must be between 1 and 65535")
	}
	if cfg.MaxConcurrent <= 0 {
		return cfg, fmt.Errorf("smtp_egress.max_concurrent must be positive")
	}
	if cfg.AckWaitSeconds <= 0 {
		return cfg, fmt.Errorf("smtp_egress.ack_wait_seconds must be positive")
	}
	if cfg.ConnectTimeoutSeconds <= 0 {
		return cfg, fmt.Errorf("smtp_egress.connect_timeout_seconds must be positive")
	}
	if cfg.ReadTimeoutSeconds <= 0 {
		return cfg, fmt.Errorf("smtp_egress.read_timeout_seconds must be positive")
	}
	if cfg.WriteTimeoutSeconds <= 0 {
		return cfg, fmt.Errorf("smtp_egress.write_timeout_seconds must be positive")
	}
	if cfg.ConnectionPoolSize <= 0 {
		return cfg, fmt.Errorf("smtp_egress.connection_pool_size must be positive")
	}
	if cfg.MaxMessagesPerConnection <= 0 {
		return cfg, fmt.Errorf("smtp_egress.max_messages_per_connection must be positive")
	}
	if cfg.MaxConnectionIdleSeconds <= 0 {
		return cfg, fmt.Errorf("smtp_egress.max_connection_idle_seconds must be positive")
	}
	if cfg.BDATChunkBytes <= 0 {
		return cfg, fmt.Errorf("smtp_egress.bdat_chunk_bytes must be positive")
	}
	if cfg.BurstWindowSeconds <= 0 {
		return cfg, fmt.Errorf("smtp_egress.burst_window_seconds must be positive")
	}
	if cfg.MaxBurst <= 0 {
		return cfg, fmt.Errorf("smtp_egress.max_burst must be positive")
	}
	if cfg.Retry.JitterPercent < 0 || cfg.Retry.JitterPercent > 100 {
		return cfg, fmt.Errorf("smtp_egress.retry.jitter_percent must be between 0 and 100")
	}
	if err := validateRetryRange("attempt_1", cfg.Retry.Attempt1MinSeconds, cfg.Retry.Attempt1MaxSeconds); err != nil {
		return cfg, err
	}
	if err := validateRetryRange("attempt_2", cfg.Retry.Attempt2MinSeconds, cfg.Retry.Attempt2MaxSeconds); err != nil {
		return cfg, err
	}
	if err := validateRetryRange("attempt_3", cfg.Retry.Attempt3MinSeconds, cfg.Retry.Attempt3MaxSeconds); err != nil {
		return cfg, err
	}
	if err := validateRetryRange("attempt_4", cfg.Retry.Attempt4MinSeconds, cfg.Retry.Attempt4MaxSeconds); err != nil {
		return cfg, err
	}
	if err := validateRetryRange("attempt_5", cfg.Retry.Attempt5MinSeconds, cfg.Retry.Attempt5MaxSeconds); err != nil {
		return cfg, err
	}
	if cfg.DestinationDefault.RatePerSecond <= 0 {
		return cfg, fmt.Errorf("smtp_egress.destination_default.rate_per_second must be positive")
	}
	if cfg.DestinationDefault.Burst <= 0 {
		return cfg, fmt.Errorf("smtp_egress.destination_default.burst must be positive")
	}
	if cfg.DestinationDefault.MaxConcurrency <= 0 {
		return cfg, fmt.Errorf("smtp_egress.destination_default.max_concurrency must be positive")
	}
	if cfg.DestinationDefault.Adaptive.Enabled {
		if cfg.DestinationDefault.Adaptive.WindowSeconds <= 0 {
			return cfg, fmt.Errorf("smtp_egress.destination_default.adaptive.window_seconds must be positive")
		}
		if cfg.DestinationDefault.Adaptive.MinSamples <= 0 {
			return cfg, fmt.Errorf("smtp_egress.destination_default.adaptive.min_samples must be positive")
		}
		if cfg.DestinationDefault.Adaptive.MinRateMultiplier <= 0 || cfg.DestinationDefault.Adaptive.MinRateMultiplier > 1 {
			return cfg, fmt.Errorf("smtp_egress.destination_default.adaptive.min_rate_multiplier must be > 0 and <= 1")
		}
		if cfg.DestinationDefault.Adaptive.RecoverySeconds <= 0 {
			return cfg, fmt.Errorf("smtp_egress.destination_default.adaptive.recovery_seconds must be positive")
		}
	}

	for poolIndex := range cfg.OwnedPools {
		pool := &cfg.OwnedPools[poolIndex]
		pool.PoolID = strings.TrimSpace(pool.PoolID)
		if pool.PoolID == "" {
			return cfg, fmt.Errorf("smtp_egress.owned_pools[%d].pool_id must not be empty", poolIndex)
		}
		for ipIndex := range pool.IPs {
			ip := &pool.IPs[ipIndex]
			ip.Address = strings.TrimSpace(ip.Address)
			if ip.Address == "" {
				return cfg, fmt.Errorf("smtp_egress.owned_pools[%d].ips[%d].address must not be empty", poolIndex, ipIndex)
			}
			if ip.WarmupStartRatePerDay <= 0 {
				return cfg, fmt.Errorf("smtp_egress.owned_pools[%d].ips[%d].warmup_start_rate_per_day must be positive", poolIndex, ipIndex)
			}
			if ip.WarmupMaxRatePerDay < ip.WarmupStartRatePerDay {
				return cfg, fmt.Errorf("smtp_egress.owned_pools[%d].ips[%d].warmup_max_rate_per_day must be >= warmup_start_rate_per_day", poolIndex, ipIndex)
			}
			if ip.WarmupDurationSeconds < 0 {
				return cfg, fmt.Errorf("smtp_egress.owned_pools[%d].ips[%d].warmup_duration_seconds must be non-negative", poolIndex, ipIndex)
			}
			if ip.MaxConcurrency < 0 {
				return cfg, fmt.Errorf("smtp_egress.owned_pools[%d].ips[%d].max_concurrency must be non-negative", poolIndex, ipIndex)
			}
		}
		publicAddresses := make(map[netip.Addr]struct{}, len(pool.SourceBindings))
		bindAddresses := make(map[netip.Addr]struct{}, len(pool.SourceBindings))
		for bindingIndex := range pool.SourceBindings {
			binding := &pool.SourceBindings[bindingIndex]
			binding.PublicAddress = strings.TrimSpace(binding.PublicAddress)
			binding.BindAddress = strings.TrimSpace(binding.BindAddress)
			publicAddress, err := netip.ParseAddr(binding.PublicAddress)
			if err != nil || publicAddress.IsUnspecified() {
				return cfg, fmt.Errorf("smtp_egress.owned_pools[%d].source_bindings[%d].public_address must be a specific IP address", poolIndex, bindingIndex)
			}
			bindAddress, err := netip.ParseAddr(binding.BindAddress)
			if err != nil || bindAddress.IsUnspecified() {
				return cfg, fmt.Errorf("smtp_egress.owned_pools[%d].source_bindings[%d].bind_address must be a specific IP address", poolIndex, bindingIndex)
			}
			if publicAddress.Is4() != bindAddress.Is4() {
				return cfg, fmt.Errorf("smtp_egress.owned_pools[%d].source_bindings[%d] addresses must use the same IP family", poolIndex, bindingIndex)
			}
			if _, exists := publicAddresses[publicAddress]; exists {
				return cfg, fmt.Errorf("smtp_egress.owned_pools[%d].source_bindings[%d].public_address %s is duplicated", poolIndex, bindingIndex, publicAddress)
			}
			if _, exists := bindAddresses[bindAddress]; exists {
				return cfg, fmt.Errorf("smtp_egress.owned_pools[%d].source_bindings[%d].bind_address %s is duplicated", poolIndex, bindingIndex, bindAddress)
			}
			publicAddresses[publicAddress] = struct{}{}
			bindAddresses[bindAddress] = struct{}{}
		}
	}

	return cfg, nil
}

// ValidateForwardingConfiguration ensures the independently started MTA and
// egress services agree on the SRS domain and key-ring references.
func ValidateForwardingConfiguration(mta SMTPMTAForwarding, egress SMTPForwarding) error {
	mtaDomain := strings.ToLower(strings.Trim(strings.TrimSpace(mta.Domain), "."))
	egressDomain := strings.ToLower(strings.Trim(strings.TrimSpace(egress.Domain), "."))
	if mtaDomain == "" || egressDomain == "" || mtaDomain != egressDomain {
		return fmt.Errorf("smtp_mta.forwarding.domain and smtp_egress.forwarding.domain must match")
	}
	if strings.TrimSpace(mta.SRS.ActiveKID) != strings.TrimSpace(egress.SRS.ActiveKID) {
		return fmt.Errorf("smtp_mta.forwarding.srs.active_kid and smtp_egress.forwarding.srs.active_kid must match")
	}
	mtaRefs := make(map[string]SecretRef, len(mta.SRS.Keys))
	for _, key := range mta.SRS.Keys {
		mtaRefs[strings.TrimSpace(key.KID)] = key.SecretRef
	}
	if len(mtaRefs) == 0 || len(mtaRefs) != len(egress.SRS.Keys) {
		return fmt.Errorf("smtp_mta and smtp_egress forwarding SRS key rings must match")
	}
	for _, key := range egress.SRS.Keys {
		mtaRef, ok := mtaRefs[strings.TrimSpace(key.KID)]
		if !ok || mtaRef != key.SecretRef {
			return fmt.Errorf("smtp_mta and smtp_egress forwarding SRS key rings must use identical key refs")
		}
	}
	return nil
}

func validateRetryRange(name string, minSeconds, maxSeconds int) error {
	if minSeconds <= 0 || maxSeconds <= 0 {
		return fmt.Errorf("smtp_egress.retry.%s min and max seconds must be positive", name)
	}
	if maxSeconds < minSeconds {
		return fmt.Errorf("smtp_egress.retry.%s max seconds must be >= min seconds", name)
	}
	return nil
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

// ResolveS3Egress normalizes and validates object storage worker settings.
func ResolveS3Egress(cfg S3Egress) (S3Egress, error) {
	cfg.NodeID = strings.TrimSpace(cfg.NodeID)
	cfg.Probes.Addr = strings.TrimSpace(cfg.Probes.Addr)
	cfg.StreamName = strings.TrimSpace(cfg.StreamName)
	cfg.Subject = strings.TrimSpace(cfg.Subject)

	if cfg.NodeID == "" {
		hostname, _ := os.Hostname()
		cfg.NodeID = strings.TrimSpace(hostname)
	}
	if cfg.NodeID == "" {
		return cfg, fmt.Errorf("s3_egress.node_id must not be empty")
	}
	if cfg.Probes.Addr == "" {
		cfg.Probes.Addr = DefaultS3EgressProbeAddr
	}
	if cfg.StreamName == "" {
		cfg.StreamName = DefaultS3EgressStreamName
	}
	if cfg.Subject == "" {
		cfg.Subject = DefaultS3EgressSubject
	}
	if cfg.MaxConcurrent <= 0 {
		return cfg, fmt.Errorf("s3_egress.max_concurrent must be positive")
	}
	if cfg.AckWaitSeconds <= 0 {
		return cfg, fmt.Errorf("s3_egress.ack_wait_seconds must be positive")
	}
	if cfg.RequestTimeoutSeconds <= 0 {
		return cfg, fmt.Errorf("s3_egress.request_timeout_seconds must be positive")
	}
	if cfg.MaxPayloadBytes <= 0 {
		return cfg, fmt.Errorf("s3_egress.max_payload_bytes must be positive")
	}
	if cfg.PerBucketRatePerSecond <= 0 {
		return cfg, fmt.Errorf("s3_egress.per_bucket_rate_per_second must be positive")
	}
	if cfg.PerBucketBurst <= 0 {
		return cfg, fmt.Errorf("s3_egress.per_bucket_burst must be positive")
	}
	if cfg.PerBucketMaxConcurrency <= 0 {
		return cfg, fmt.Errorf("s3_egress.per_bucket_max_concurrency must be positive")
	}
	if cfg.Retry.JitterPercent < 0 || cfg.Retry.JitterPercent > 100 {
		return cfg, fmt.Errorf("s3_egress.retry.jitter_percent must be between 0 and 100")
	}
	if err := validateS3RetryRange("attempt_1", cfg.Retry.Attempt1MinSeconds, cfg.Retry.Attempt1MaxSeconds); err != nil {
		return cfg, err
	}
	if err := validateS3RetryRange("attempt_2", cfg.Retry.Attempt2MinSeconds, cfg.Retry.Attempt2MaxSeconds); err != nil {
		return cfg, err
	}
	if err := validateS3RetryRange("attempt_3", cfg.Retry.Attempt3MinSeconds, cfg.Retry.Attempt3MaxSeconds); err != nil {
		return cfg, err
	}
	if err := validateS3RetryRange("attempt_4", cfg.Retry.Attempt4MinSeconds, cfg.Retry.Attempt4MaxSeconds); err != nil {
		return cfg, err
	}
	if err := validateS3RetryRange("attempt_5", cfg.Retry.Attempt5MinSeconds, cfg.Retry.Attempt5MaxSeconds); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// ResolveLedgerWriter normalizes and validates ClickHouse ledger worker
// settings.
func ResolveLedgerWriter(cfg LedgerWriter) (LedgerWriter, error) {
	cfg.NodeID = strings.TrimSpace(cfg.NodeID)
	cfg.Probes.Addr = strings.TrimSpace(cfg.Probes.Addr)
	cfg.StreamName = strings.TrimSpace(cfg.StreamName)
	cfg.Subject = strings.TrimSpace(cfg.Subject)
	cfg.SubjectWildcard = strings.TrimSpace(cfg.SubjectWildcard)
	cfg.ConsumerName = strings.TrimSpace(cfg.ConsumerName)

	if cfg.NodeID == "" {
		hostname, _ := os.Hostname()
		cfg.NodeID = strings.TrimSpace(hostname)
	}
	if cfg.NodeID == "" {
		return cfg, fmt.Errorf("ledger_writer.node_id must not be empty")
	}
	if cfg.Probes.Addr == "" {
		cfg.Probes.Addr = DefaultLedgerWriterProbeAddr
	}
	if cfg.StreamName == "" {
		cfg.StreamName = DefaultLedgerWriterStreamName
	}
	if cfg.Subject == "" {
		cfg.Subject = DefaultLedgerWriterSubject
	}
	if cfg.SubjectWildcard == "" {
		cfg.SubjectWildcard = DefaultLedgerWriterSubjectWildcard
	}
	if cfg.ConsumerName == "" {
		cfg.ConsumerName = DefaultLedgerWriterConsumerName
	}
	if cfg.BatchSize <= 0 {
		return cfg, fmt.Errorf("ledger_writer.batch_size must be positive")
	}
	if cfg.FlushIntervalMS <= 0 {
		return cfg, fmt.Errorf("ledger_writer.flush_interval_ms must be positive")
	}
	if cfg.AckWaitSeconds <= 0 {
		return cfg, fmt.Errorf("ledger_writer.ack_wait_seconds must be positive")
	}
	if cfg.MaxPending <= 0 {
		return cfg, fmt.Errorf("ledger_writer.max_pending must be positive")
	}
	if cfg.InsertTimeoutSeconds <= 0 {
		return cfg, fmt.Errorf("ledger_writer.insert_timeout_seconds must be positive")
	}
	return cfg, nil
}

// ResolveAbuseControl normalizes and validates abuse-control worker settings.
func ResolveAbuseControl(cfg AbuseControl) (AbuseControl, error) {
	cfg.NodeID = strings.TrimSpace(cfg.NodeID)
	cfg.Probes.Addr = strings.TrimSpace(cfg.Probes.Addr)
	cfg.StreamName = strings.TrimSpace(cfg.StreamName)
	cfg.Subject = strings.TrimSpace(cfg.Subject)
	cfg.SubjectWildcard = strings.TrimSpace(cfg.SubjectWildcard)
	cfg.ConsumerName = strings.TrimSpace(cfg.ConsumerName)

	if cfg.NodeID == "" {
		hostname, _ := os.Hostname()
		cfg.NodeID = strings.TrimSpace(hostname)
	}
	if cfg.NodeID == "" {
		return cfg, fmt.Errorf("abuse_control.node_id must not be empty")
	}
	if cfg.Probes.Addr == "" {
		cfg.Probes.Addr = DefaultAbuseControlProbeAddr
	}
	if cfg.StreamName == "" {
		cfg.StreamName = DefaultLedgerWriterStreamName
	}
	if cfg.Subject == "" {
		cfg.Subject = DefaultLedgerWriterSubject
	}
	if cfg.SubjectWildcard == "" {
		cfg.SubjectWildcard = DefaultLedgerWriterSubjectWildcard
	}
	if cfg.ConsumerName == "" {
		cfg.ConsumerName = DefaultAbuseControlConsumerName
	}
	if cfg.AckWaitSeconds <= 0 {
		cfg.AckWaitSeconds = DefaultAbuseControlAckWaitSeconds
	}
	if cfg.MaxPending <= 0 {
		cfg.MaxPending = DefaultAbuseControlMaxPending
	}
	if cfg.SweepIntervalSeconds <= 0 {
		cfg.SweepIntervalSeconds = DefaultAbuseControlSweepIntervalSeconds
	}
	if cfg.SweepLookbackSeconds <= 0 {
		cfg.SweepLookbackSeconds = DefaultAbuseControlSweepLookbackSeconds
	}
	if cfg.SweepLimit <= 0 {
		cfg.SweepLimit = DefaultAbuseControlSweepLimit
	}
	if cfg.EvaluationTimeoutSeconds <= 0 {
		cfg.EvaluationTimeoutSeconds = DefaultAbuseControlEvaluationTimeoutSeconds
	}
	return cfg, nil
}

// ResolveBillingWorker normalizes billing-worker collection settings.
func ResolveBillingWorker(cfg BillingWorker) (BillingWorker, error) {
	cfg.Probes.Addr = strings.TrimSpace(cfg.Probes.Addr)
	if cfg.Probes.Addr == "" {
		cfg.Probes.Addr = DefaultBillingWorkerProbeAddr
	}
	if cfg.SnapshotIntervalSeconds <= 0 {
		cfg.SnapshotIntervalSeconds = DefaultBillingWorkerSnapshotIntervalSeconds
	}
	if cfg.AggregationIntervalSeconds <= 0 {
		cfg.AggregationIntervalSeconds = DefaultBillingWorkerAggregationIntervalSeconds
	}
	if cfg.UsageEnforcementSeconds <= 0 {
		cfg.UsageEnforcementSeconds = DefaultBillingWorkerUsageEnforcementSeconds
	}
	if cfg.SnapshotBatchSize <= 0 {
		cfg.SnapshotBatchSize = DefaultBillingWorkerSnapshotBatchSize
	}
	if cfg.AggregationBatchSize <= 0 {
		cfg.AggregationBatchSize = DefaultBillingWorkerAggregationBatchSize
	}
	if cfg.FinalSpoolRetentionSeconds <= 0 {
		cfg.FinalSpoolRetentionSeconds = DefaultBillingWorkerFinalSpoolRetentionSeconds
	}
	return cfg, nil
}

// ResolvePaddleBilling normalizes and validates Paddle Billing settings.
func ResolvePaddleBilling(cfg PaddleBilling) (PaddleBilling, error) {
	cfg.Environment = strings.ToLower(strings.TrimSpace(cfg.Environment))
	if cfg.Environment == "" {
		cfg.Environment = "sandbox"
	}
	switch cfg.Environment {
	case "sandbox", "production":
	default:
		return cfg, fmt.Errorf("paddle.environment must be sandbox or production")
	}
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.WebhookSecret = strings.TrimSpace(cfg.WebhookSecret)
	return cfg, nil
}

// ResolveOutboundScan normalizes and validates outbound-scan worker settings.
func ResolveOutboundScan(cfg OutboundScan) (OutboundScan, error) {
	cfg, err := resolveOutboundScanIdentity(cfg)
	if err != nil {
		return cfg, err
	}
	cfg = applyOutboundScanWorkerDefaults(cfg)
	return resolveOutboundScanThresholds(cfg)
}

// resolveOutboundScanIdentity trims the worker's names and fills the node, probe, stream, subject,
// and consumer defaults.
func resolveOutboundScanIdentity(cfg OutboundScan) (OutboundScan, error) {
	cfg.NodeID = strings.TrimSpace(cfg.NodeID)
	cfg.Probes.Addr = strings.TrimSpace(cfg.Probes.Addr)
	cfg.StreamName = strings.TrimSpace(cfg.StreamName)
	cfg.Subject = strings.TrimSpace(cfg.Subject)
	cfg.ConsumerName = strings.TrimSpace(cfg.ConsumerName)

	if cfg.NodeID == "" {
		hostname, _ := os.Hostname()
		cfg.NodeID = strings.TrimSpace(hostname)
	}
	if cfg.NodeID == "" {
		return cfg, fmt.Errorf("outbound_scan.node_id must not be empty")
	}
	if cfg.Probes.Addr == "" {
		cfg.Probes.Addr = DefaultOutboundScanProbeAddr
	}
	if cfg.StreamName == "" {
		cfg.StreamName = DefaultOutboundScanStreamName
	}
	if cfg.Subject == "" {
		cfg.Subject = DefaultOutboundScanSubject
	}
	if cfg.ConsumerName == "" {
		cfg.ConsumerName = DefaultOutboundScanConsumerName
	}
	return cfg, nil
}

// applyOutboundScanWorkerDefaults fills the consumer, scan, and sweep limits left unset.
func applyOutboundScanWorkerDefaults(cfg OutboundScan) OutboundScan {
	if cfg.AckWaitSeconds <= 0 {
		cfg.AckWaitSeconds = DefaultOutboundScanAckWaitSeconds
	}
	if cfg.MaxPending <= 0 {
		cfg.MaxPending = DefaultOutboundScanMaxPending
	}
	if cfg.MaxDeliver <= 0 {
		cfg.MaxDeliver = DefaultOutboundScanMaxDeliver
	}
	if cfg.ScanTimeoutSeconds <= 0 {
		cfg.ScanTimeoutSeconds = DefaultRspamdTimeoutSeconds
	}
	if cfg.MaxMessageBytes <= 0 {
		cfg.MaxMessageBytes = DefaultOutboundScanMaxMessageBytes
	}
	if cfg.SweepIntervalSeconds <= 0 {
		cfg.SweepIntervalSeconds = DefaultOutboundScanSweepIntervalSeconds
	}
	if cfg.FindingWindowSeconds <= 0 {
		cfg.FindingWindowSeconds = DefaultOutboundScanFindingWindowSeconds
	}
	if cfg.FindingMinScanned <= 0 {
		cfg.FindingMinScanned = DefaultOutboundScanFindingMinScanned
	}
	return cfg
}

// resolveOutboundScanThresholds fills and validates the spam-rate and malware thresholds that
// raise a finding: each within range, and critical at or above high.
func resolveOutboundScanThresholds(cfg OutboundScan) (OutboundScan, error) {
	if cfg.SpamRateHighThreshold <= 0 {
		cfg.SpamRateHighThreshold = DefaultOutboundScanSpamRateHighThreshold
	}
	if cfg.SpamRateHighThreshold > 1 {
		return cfg, fmt.Errorf("outbound_scan.spam_rate_high_threshold must be <= 1")
	}
	if cfg.SpamRateCriticalThreshold <= 0 {
		cfg.SpamRateCriticalThreshold = DefaultOutboundScanSpamRateCriticalThreshold
	}
	if cfg.SpamRateCriticalThreshold > 1 {
		return cfg, fmt.Errorf("outbound_scan.spam_rate_critical_threshold must be <= 1")
	}
	if cfg.SpamRateCriticalThreshold < cfg.SpamRateHighThreshold {
		return cfg, fmt.Errorf("outbound_scan.spam_rate_critical_threshold must be >= spam_rate_high_threshold")
	}
	if cfg.MalwareHighCount <= 0 {
		cfg.MalwareHighCount = DefaultOutboundScanMalwareHighCount
	}
	if cfg.MalwareCriticalCount <= 0 {
		cfg.MalwareCriticalCount = DefaultOutboundScanMalwareCriticalCount
	}
	if cfg.MalwareCriticalCount < cfg.MalwareHighCount {
		return cfg, fmt.Errorf("outbound_scan.malware_critical_count must be >= malware_high_count")
	}
	return cfg, nil
}

// ResolveClickHouse normalizes non-secret ClickHouse settings.
func ResolveClickHouse(cfg ClickHouse) (ClickHouse, error) {
	cfg.Database = strings.TrimSpace(cfg.Database)
	if cfg.Database == "" {
		cfg.Database = DefaultClickHouseDatabase
	}
	cfg.TLSCAFile = strings.TrimSpace(cfg.TLSCAFile)
	return cfg, nil
}

func validateS3RetryRange(name string, minSeconds, maxSeconds int) error {
	if minSeconds <= 0 || maxSeconds <= 0 {
		return fmt.Errorf("s3_egress.retry.%s min and max seconds must be positive", name)
	}
	if maxSeconds < minSeconds {
		return fmt.Errorf("s3_egress.retry.%s max seconds must be >= min seconds", name)
	}
	return nil
}

func validateHMACSigning(env, label string, ring HMACKeyRing) error {
	if ring.ActiveKID == "" {
		return fmt.Errorf("%s.active_kid must not be empty", label)
	}
	if len(ring.Keys) == 0 {
		return fmt.Errorf("%s.keys must not be empty", label)
	}
	seen := make(map[string]struct{}, len(ring.Keys))
	activeFound := false
	for i, key := range ring.Keys {
		if key.KID == "" {
			return fmt.Errorf("%s.keys[%d].kid must not be empty", label, i)
		}
		if _, ok := seen[key.KID]; ok {
			return fmt.Errorf("%s.keys[%d].kid %q is duplicated", label, i, key.KID)
		}
		seen[key.KID] = struct{}{}
		if len(key.Secret) < 32 {
			return fmt.Errorf("%s.keys[%d].secret must be at least 32 characters", label, i)
		}
		if strings.EqualFold(strings.TrimSpace(env), "production") && isDevelopmentWebhookSecret(key.Secret) {
			return fmt.Errorf("%s.keys[%d].secret must not use a development placeholder in production", label, i)
		}
		if key.KID == ring.ActiveKID {
			activeFound = true
		}
	}
	if !activeFound {
		return fmt.Errorf("%s.active_kid %q does not match any configured key", label, ring.ActiveKID)
	}
	return nil
}

func isDevelopmentWebhookSecret(secret string) bool {
	normalized := strings.ToLower(strings.TrimSpace(secret))
	return strings.Contains(normalized, "change-me") ||
		strings.Contains(normalized, "local-dev") ||
		strings.Contains(normalized, "development")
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

// ResolveSMTPFeedback normalizes and validates the feedback service settings.
func ResolveSMTPFeedback(cfg SMTPFeedback) (SMTPFeedback, error) {
	return ResolveSMTPFeedbackForEnv("", cfg)
}

// ResolveSMTPFeedbackForEnv normalizes and validates the feedback service settings.
func ResolveSMTPFeedbackForEnv(env string, cfg SMTPFeedback) (SMTPFeedback, error) {
	cfg.Addr = strings.TrimSpace(cfg.Addr)
	cfg.StreamName = strings.TrimSpace(cfg.StreamName)
	cfg.Subject = strings.TrimSpace(cfg.Subject)
	cfg.RawSubject = strings.TrimSpace(cfg.RawSubject)
	cfg.ConsumerName = strings.TrimSpace(cfg.ConsumerName)
	cfg.RawConsumerName = strings.TrimSpace(cfg.RawConsumerName)
	cfg.ReportDomains = normalizeDomainList(cfg.ReportDomains)
	cfg.OneClick.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.OneClick.BaseURL), "/")
	cfg.OneClick.TokenIssuer = strings.TrimSpace(cfg.OneClick.TokenIssuer)
	cfg.OneClick.TokenAudience = strings.TrimSpace(cfg.OneClick.TokenAudience)
	cfg.OneClick.Signing.ActiveKID = strings.TrimSpace(cfg.OneClick.Signing.ActiveKID)
	for i := range cfg.OneClick.Signing.Keys {
		cfg.OneClick.Signing.Keys[i].KID = strings.TrimSpace(cfg.OneClick.Signing.Keys[i].KID)
		cfg.OneClick.Signing.Keys[i].Secret = strings.TrimSpace(cfg.OneClick.Signing.Keys[i].Secret)
	}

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
	if cfg.OneClick.BaseURL == "" {
		return cfg, fmt.Errorf("smtp_feedback.one_click.base_url must not be empty")
	}
	oneClickURL, err := url.ParseRequestURI(cfg.OneClick.BaseURL)
	if err != nil {
		return cfg, fmt.Errorf("smtp_feedback.one_click.base_url must be a valid URL: %w", err)
	}
	if oneClickURL.Host == "" || (oneClickURL.Scheme != "https" && !allowInsecureLocalURL(env, oneClickURL)) {
		return cfg, fmt.Errorf("smtp_feedback.one_click.base_url must be an absolute https URL")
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
		return cfg, err
	}
	if cfg.GlobalSuppression.DistinctTenantThreshold <= 0 {
		cfg.GlobalSuppression.DistinctTenantThreshold = DefaultSMTPFeedbackGlobalThreshold
	}
	if cfg.GlobalSuppression.WindowDays <= 0 {
		cfg.GlobalSuppression.WindowDays = DefaultSMTPFeedbackGlobalWindowDays
	}
	if cfg.Learning.PreAuthRatePerMinute <= 0 {
		cfg.Learning.PreAuthRatePerMinute = DefaultSMTPFeedbackLearningPreAuthRatePerMinute
	}
	if cfg.Learning.PreAuthBurst <= 0 {
		cfg.Learning.PreAuthBurst = DefaultSMTPFeedbackLearningPreAuthBurst
	}
	if cfg.Learning.TenantRatePerMinute <= 0 {
		cfg.Learning.TenantRatePerMinute = DefaultSMTPFeedbackLearningTenantRatePerMinute
	}
	if cfg.Learning.TenantBurst <= 0 {
		cfg.Learning.TenantBurst = DefaultSMTPFeedbackLearningTenantBurst
	}
	if cfg.Learning.MaxConcurrency <= 0 {
		cfg.Learning.MaxConcurrency = DefaultSMTPFeedbackLearningMaxConcurrency
	}
	return cfg, nil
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

// ResolveMessageSpool normalizes and validates the shared message spool
// filesystem root and the optional listener-local work root.
func ResolveMessageSpool(cfg MessageSpool) (MessageSpool, error) {
	rootPath := strings.TrimSpace(cfg.RootPath)
	if rootPath == "" {
		return cfg, fmt.Errorf("message_spool.root_path must not be empty")
	}

	cleanRoot := filepath.Clean(rootPath)
	if cleanRoot == "." {
		return cfg, fmt.Errorf("message_spool.root_path must not resolve to the current directory")
	}

	workRootPath := strings.TrimSpace(cfg.WorkRootPath)
	if workRootPath == "" {
		workRootPath = defaultMessageSpoolWorkRoot(cleanRoot)
	} else {
		workRootPath = filepath.Clean(workRootPath)
		if workRootPath == "." {
			return cfg, fmt.Errorf("message_spool.work_root_path must not resolve to the current directory")
		}
	}
	if sameFilesystemPath(cleanRoot, workRootPath) {
		return cfg, fmt.Errorf("message_spool.work_root_path must not resolve to message_spool.root_path")
	}

	cfg.RootPath = cleanRoot
	cfg.WorkRootPath = workRootPath
	return cfg, nil
}

func defaultMessageSpoolWorkRoot(rootPath string) string {
	dir := filepath.Dir(rootPath)
	base := filepath.Base(rootPath)
	switch {
	case base == "spool":
		base = "work"
	case strings.HasSuffix(base, "-spool"):
		base = strings.TrimSuffix(base, "-spool") + "-work"
	default:
		base += "-work"
	}
	if dir == "." {
		return base
	}
	return filepath.Join(dir, base)
}

func sameFilesystemPath(left, right string) bool {
	leftAbs, leftErr := filepath.Abs(filepath.Clean(left))
	rightAbs, rightErr := filepath.Abs(filepath.Clean(right))
	if leftErr == nil && rightErr == nil {
		return leftAbs == rightAbs
	}
	return filepath.Clean(left) == filepath.Clean(right)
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

// ResolveControlPlane normalizes and validates the control-plane service
// settings for the given application environment.
func ResolveControlPlane(env string, cfg ControlPlane) (ControlPlane, error) {
	cfg.Addr = strings.TrimSpace(cfg.Addr)
	if cfg.Addr == "" {
		cfg.Addr = DefaultControlPlaneAddr
	}
	rateLimits, err := ResolveControlPlaneRateLimits(cfg.RateLimits)
	if err != nil {
		return cfg, err
	}
	cfg.RateLimits = rateLimits

	cfg.DNS.PlatformZone = strings.TrimSpace(cfg.DNS.PlatformZone)
	if cfg.DNS.PlatformZone == "" {
		cfg.DNS.PlatformZone = "corbie.mx"
	}
	cfg.DNS.InboundSMTPHostname = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(cfg.DNS.InboundSMTPHostname)), ".")
	if cfg.DNS.InboundSMTPHostname == "" {
		return cfg, fmt.Errorf("control_plane.dns.inbound_smtp_hostname must not be empty")
	}
	authorizedSources, err := normalizeAuthorizedSendingSources(cfg.DNS.AuthorizedSendingSources)
	if err != nil {
		return cfg, fmt.Errorf("control_plane.dns.authorized_sending_sources: %w", err)
	}
	cfg.DNS.AuthorizedSendingSources = authorizedSources
	if cfg.DNS.RecordTTLSeconds <= 0 {
		cfg.DNS.RecordTTLSeconds = 300
	}

	auth := cfg.Auth
	auth.Issuer = strings.TrimSpace(auth.Issuer)
	auth.JWKSURL = strings.TrimSpace(auth.JWKSURL)
	auth.Audiences = normalizeStringSlice(auth.Audiences)
	auth.InteractiveClientIDs = normalizeStringSlice(auth.InteractiveClientIDs)
	auth.AllowedAlgorithms = normalizeStringSlice(auth.AllowedAlgorithms)
	if len(auth.AllowedAlgorithms) == 0 {
		auth.AllowedAlgorithms = []string{"RS256"}
	}
	if auth.ClockSkewSeconds <= 0 {
		auth.ClockSkewSeconds = DefaultControlPlaneAuthClockSkew
	}
	if auth.RefreshIntervalSeconds <= 0 {
		auth.RefreshIntervalSeconds = DefaultControlPlaneJWKSRefresh
	}
	if auth.RefreshTimeoutSeconds <= 0 {
		auth.RefreshTimeoutSeconds = DefaultControlPlaneJWKSFetch
	}
	if strings.EqualFold(strings.TrimSpace(env), "production") && !auth.Enabled {
		return cfg, fmt.Errorf("control_plane.auth.enabled must be true when APP_ENV=production")
	}
	if auth.Enabled {
		if auth.Issuer == "" {
			return cfg, fmt.Errorf("control_plane.auth.issuer must not be empty when auth is enabled")
		}
		if _, err := url.ParseRequestURI(auth.Issuer); err != nil {
			return cfg, fmt.Errorf("control_plane.auth.issuer must be a valid URL: %w", err)
		}
		if len(auth.Audiences) == 0 {
			return cfg, fmt.Errorf("control_plane.auth.audiences must not be empty when auth is enabled")
		}
		if len(auth.InteractiveClientIDs) == 0 {
			return cfg, fmt.Errorf("control_plane.auth.interactive_client_ids must not be empty when auth is enabled")
		}
		if auth.JWKSURL == "" {
			auth.JWKSURL = strings.TrimRight(auth.Issuer, "/") + "/oauth/v2/keys"
		}
		if _, err := url.ParseRequestURI(auth.JWKSURL); err != nil {
			return cfg, fmt.Errorf("control_plane.auth.jwks_url must be a valid URL: %w", err)
		}
		if auth.IntrospectionURL == "" {
			auth.IntrospectionURL = strings.TrimRight(auth.Issuer, "/") + "/oauth/v2/introspect"
		}
		if _, err := url.ParseRequestURI(auth.IntrospectionURL); err != nil {
			return cfg, fmt.Errorf("control_plane.auth.introspection_url must be a valid URL: %w", err)
		}
	}
	cfg.Auth = auth

	zitadelCfg := cfg.Zitadel
	zitadelCfg.BaseURL = strings.TrimRight(strings.TrimSpace(zitadelCfg.BaseURL), "/")
	zitadelCfg.AdminPAT = strings.TrimSpace(zitadelCfg.AdminPAT)
	zitadelCfg.MxRavenProjectID = strings.TrimSpace(zitadelCfg.MxRavenProjectID)
	zitadelCfg.TenantRoleKeys = normalizeStringSlice(zitadelCfg.TenantRoleKeys)
	zitadelCfg.TenantAdminRole = strings.TrimSpace(zitadelCfg.TenantAdminRole)
	if zitadelCfg.TenantAdminRole == "" {
		zitadelCfg.TenantAdminRole = "ORG_MXRAVEN_TENANT_USER_ADMIN"
	}
	if zitadelCfg.TimeoutSeconds <= 0 {
		zitadelCfg.TimeoutSeconds = DefaultZitadelAdminTimeout
	}
	zitadelFieldsSet := 0
	for _, value := range []string{
		zitadelCfg.BaseURL,
		zitadelCfg.AdminPAT,
		zitadelCfg.MxRavenProjectID,
	} {
		if value != "" {
			zitadelFieldsSet++
		}
	}
	if len(zitadelCfg.TenantRoleKeys) > 0 {
		zitadelFieldsSet++
	}
	if zitadelFieldsSet > 0 {
		if !zitadelCfg.IsConfigured() {
			return cfg, fmt.Errorf("control_plane.zitadel requires base_url, admin_pat, mxraven_project_id, and tenant_role_keys when configured")
		}
		if _, err := url.ParseRequestURI(zitadelCfg.BaseURL); err != nil {
			return cfg, fmt.Errorf("control_plane.zitadel.base_url must be a valid URL: %w", err)
		}
	}
	cfg.Zitadel = zitadelCfg

	registration := cfg.Registration
	registration.AccountOrganizationID = strings.TrimSpace(registration.AccountOrganizationID)
	registration.TurnstileSecret = strings.TrimSpace(registration.TurnstileSecret)
	registration.TurnstileVerifyURL = strings.TrimRight(strings.TrimSpace(registration.TurnstileVerifyURL), "/")
	if registration.TurnstileVerifyURL == "" {
		registration.TurnstileVerifyURL = DefaultControlPlaneTurnstileVerifyURL
	}
	if registration.TurnstileTimeoutSeconds <= 0 {
		registration.TurnstileTimeoutSeconds = DefaultControlPlaneTurnstileTimeout
	}
	if registration.RequestsPerMinute <= 0 {
		registration.RequestsPerMinute = DefaultControlPlaneRegistrationPerMinute
	}
	if registration.Burst <= 0 {
		registration.Burst = DefaultControlPlaneRegistrationBurst
	}
	if registration.Enabled {
		if !cfg.Zitadel.IsConfigured() {
			return cfg, fmt.Errorf("control_plane.registration.enabled requires control_plane.zitadel to be configured")
		}
		if registration.AccountOrganizationID == "" {
			return cfg, fmt.Errorf("control_plane.registration.account_organization_id must not be empty when registration is enabled")
		}
		if registration.TurnstileSecretRef.IsZero() && registration.TurnstileSecret == "" {
			return cfg, fmt.Errorf("control_plane.registration.turnstile_secret_ref must not be empty when registration is enabled")
		}
		if _, err := url.ParseRequestURI(registration.TurnstileVerifyURL); err != nil {
			return cfg, fmt.Errorf("control_plane.registration.turnstile_verify_url must be a valid URL: %w", err)
		}
	}
	cfg.Registration = registration

	platformMail, err := ResolveControlPlanePlatformMail(env, cfg.PlatformMail, cfg.ForwardingVerification)
	if err != nil {
		return cfg, err
	}
	cfg.PlatformMail = platformMail
	cfg.ForwardingVerification = ControlPlaneLegacyForwardingVerification{}

	return cfg, nil
}

// ResolveControlPlanePlatformMail normalizes and validates the platform mail
// settings. It fails when the retired forwarding_verification section is still
// present, because a silently ignored section would leave platform mail
// unconfigured while the operator believes it is set up.
func ResolveControlPlanePlatformMail(env string, cfg ControlPlanePlatformMail, legacy ControlPlaneLegacyForwardingVerification) (ControlPlanePlatformMail, error) {
	if legacy != (ControlPlaneLegacyForwardingVerification{}) {
		return ControlPlanePlatformMail{}, fmt.Errorf("control_plane.forwarding_verification was renamed to control_plane.platform_mail; move enabled, confirmation_base_url, and the smtp block there, and move smtp.from_address up to from_address")
	}
	production := strings.EqualFold(strings.TrimSpace(env), "production")
	cfg.FromAddress = strings.TrimSpace(cfg.FromAddress)
	cfg.ReplyToAddress = strings.TrimSpace(cfg.ReplyToAddress)
	cfg.SupportAddress = strings.TrimSpace(cfg.SupportAddress)
	cfg.DashboardBaseURL = strings.TrimRight(strings.TrimSpace(cfg.DashboardBaseURL), "/")
	cfg.SiteBaseURL = strings.TrimRight(strings.TrimSpace(cfg.SiteBaseURL), "/")
	cfg.ConfirmationBaseURL = strings.TrimRight(strings.TrimSpace(cfg.ConfirmationBaseURL), "/")
	cfg.SMTP.Host = strings.TrimSpace(cfg.SMTP.Host)
	cfg.SMTP.TLSMode = strings.ToLower(strings.TrimSpace(cfg.SMTP.TLSMode))
	cfg.SMTP.EHLOHostname = strings.TrimSpace(cfg.SMTP.EHLOHostname)
	cfg.SMTP.Username = strings.TrimSpace(cfg.SMTP.Username)
	if cfg.SMTP.Port == 0 {
		cfg.SMTP.Port = 587
	}
	if cfg.SMTP.TLSMode == "" {
		cfg.SMTP.TLSMode = "starttls_required"
	}
	if cfg.SMTP.ConnectTimeoutSeconds <= 0 {
		cfg.SMTP.ConnectTimeoutSeconds = 10
	}
	if cfg.SMTP.ReadTimeoutSeconds <= 0 {
		cfg.SMTP.ReadTimeoutSeconds = 30
	}
	if cfg.SMTP.WriteTimeoutSeconds <= 0 {
		cfg.SMTP.WriteTimeoutSeconds = 30
	}
	if !cfg.Enabled {
		return cfg, nil
	}
	if _, parseErr := mailaddr.ParseMailbox(cfg.FromAddress); parseErr != nil {
		return cfg, fmt.Errorf("control_plane.platform_mail.from_address must be a valid mailbox: %w", parseErr)
	}
	if _, parseErr := mailaddr.ParseMailbox(cfg.ReplyToAddress); parseErr != nil {
		return cfg, fmt.Errorf("control_plane.platform_mail.reply_to_address must be a valid mailbox: %w", parseErr)
	}
	if _, parseErr := mailaddr.ParseMailbox(cfg.SupportAddress); parseErr != nil {
		return cfg, fmt.Errorf("control_plane.platform_mail.support_address must be a valid mailbox: %w", parseErr)
	}
	if err := requirePlatformMailBaseURL("dashboard_base_url", cfg.DashboardBaseURL, production, true); err != nil {
		return cfg, err
	}
	if err := requirePlatformMailBaseURL("site_base_url", cfg.SiteBaseURL, production, true); err != nil {
		return cfg, err
	}
	if err := requirePlatformMailBaseURL("confirmation_base_url", cfg.ConfirmationBaseURL, production, false); err != nil {
		return cfg, err
	}
	if cfg.SMTP.Host == "" {
		return cfg, fmt.Errorf("control_plane.platform_mail.smtp.host must not be empty when enabled")
	}
	if cfg.SMTP.Port < 1 || cfg.SMTP.Port > 65535 {
		return cfg, fmt.Errorf("control_plane.platform_mail.smtp.port must be between 1 and 65535")
	}
	if cfg.SMTP.TLSMode != "starttls_required" {
		// The SDK submission client always negotiates STARTTLS and marks the dialer
		// as requiring TLS, so implicit TLS cannot be honoured. Rejecting it here is
		// better than accepting it and connecting in a mode nobody chose.
		return cfg, fmt.Errorf("control_plane.platform_mail.smtp.tls_mode must be starttls_required: the submission client negotiates STARTTLS and cannot connect with implicit TLS")
	}
	if cfg.SMTP.EHLOHostname == "" {
		return cfg, fmt.Errorf("control_plane.platform_mail.smtp.ehlo_hostname must not be empty when enabled")
	}
	// The credentials are required, but only the control plane resolves them: every
	// service loads this shared block and would otherwise fail startup on a secret
	// its own Vault policy cannot read and it never uses. The refs are the part every
	// caller can be held to; the control plane turns an unresolvable or empty secret
	// into a fatal transport construction error before it serves traffic.
	if cfg.SMTP.UsernameRef.IsZero() || cfg.SMTP.PasswordRef.IsZero() {
		return cfg, fmt.Errorf("control_plane.platform_mail.smtp username_ref and password_ref must be set when enabled")
	}
	return cfg, nil
}

// requirePlatformMailBaseURL validates one configured base URL. A trailing path
// is allowed, but a userinfo, query, or fragment is not, because the sender
// appends its own path or fragment to it.
func requirePlatformMailBaseURL(key, raw string, production, allowHTTPSOnlyInProduction bool) error {
	if raw == "" {
		return fmt.Errorf("control_plane.platform_mail.%s must not be empty when enabled", key)
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" {
		return fmt.Errorf("control_plane.platform_mail.%s must be an absolute URL", key)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("control_plane.platform_mail.%s must not contain userinfo, a query, or a fragment", key)
	}
	if allowHTTPSOnlyInProduction && parsed.Scheme != "https" && production {
		return fmt.Errorf("control_plane.platform_mail.%s must use https in production", key)
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return fmt.Errorf("control_plane.platform_mail.%s must use http or https", key)
	}
	return nil
}

// ResolveControlPlaneRateLimits normalizes and validates distributed API rate-limit settings.
func ResolveControlPlaneRateLimits(cfg ControlPlaneRateLimits) (ControlPlaneRateLimits, error) {
	cfg.Backend = strings.ToLower(strings.TrimSpace(cfg.Backend))
	if cfg.Backend == "" {
		cfg.Backend = DefaultControlPlaneRateLimitBackend
	}
	if cfg.Backend != "valkey" {
		return cfg, fmt.Errorf("control_plane.rate_limits.backend must be valkey")
	}

	cfg.Valkey.Addresses = normalizeStringSlice(cfg.Valkey.Addresses)
	if len(cfg.Valkey.Addresses) == 0 {
		cfg.Valkey.Addresses = []string{DefaultControlPlaneRateLimitValkeyAddress}
	}
	cfg.Valkey.Username = strings.TrimSpace(cfg.Valkey.Username)
	cfg.Valkey.Password = strings.TrimSpace(cfg.Valkey.Password)
	cfg.Valkey.TLSCAFile = strings.TrimSpace(cfg.Valkey.TLSCAFile)
	cfg.Valkey.TLSServerName = strings.TrimSpace(cfg.Valkey.TLSServerName)
	cfg.Valkey.KeyPrefix = strings.Trim(strings.TrimSpace(cfg.Valkey.KeyPrefix), ":")
	if cfg.Valkey.KeyPrefix == "" {
		cfg.Valkey.KeyPrefix = DefaultControlPlaneRateLimitValkeyKeyPrefix
	}
	if cfg.Valkey.DB < 0 {
		return cfg, fmt.Errorf("control_plane.rate_limits.valkey.db must be non-negative")
	}
	if cfg.Valkey.ConnectTimeoutSeconds < 0 {
		return cfg, fmt.Errorf("control_plane.rate_limits.valkey.connect_timeout_seconds must be non-negative")
	}
	if cfg.Valkey.ConnectTimeoutSeconds == 0 {
		cfg.Valkey.ConnectTimeoutSeconds = DefaultControlPlaneRateLimitValkeyConnect
	}

	return cfg, nil
}

func normalizeAuthorizedSendingSources(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, fmt.Errorf("must contain at least one source")
	}
	if len(values) > 256 {
		return nil, fmt.Errorf("must contain no more than 256 sources")
	}

	type parsedSource struct {
		text   string
		addr   netip.Addr
		prefix netip.Prefix
	}
	parsed := make([]parsedSource, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, fmt.Errorf("sources must not be empty")
		}

		if strings.Contains(value, "/") {
			prefix, err := netip.ParsePrefix(value)
			if err != nil {
				return nil, fmt.Errorf("parse %q: %w", value, err)
			}
			if !prefix.Addr().Is4() || (prefix.Bits() != 22 && prefix.Bits() != 24) {
				return nil, fmt.Errorf("%q must be an IPv4 /22 or /24", value)
			}
			if prefix != prefix.Masked() {
				return nil, fmt.Errorf("%q must use its canonical network address %q", value, prefix.Masked())
			}
			if err := validatePublicSendingAddr(prefix.Addr()); err != nil {
				return nil, fmt.Errorf("%q: %w", value, err)
			}
			canonical := prefix.String()
			if _, ok := seen[canonical]; ok {
				return nil, fmt.Errorf("duplicate source %q", canonical)
			}
			seen[canonical] = struct{}{}
			parsed = append(parsed, parsedSource{text: canonical, prefix: prefix})
			continue
		}

		addr, err := netip.ParseAddr(value)
		if err != nil {
			return nil, fmt.Errorf("parse %q: %w", value, err)
		}
		addr = addr.Unmap()
		if err := validatePublicSendingAddr(addr); err != nil {
			return nil, fmt.Errorf("%q: %w", value, err)
		}
		canonical := addr.String()
		if _, ok := seen[canonical]; ok {
			return nil, fmt.Errorf("duplicate source %q", canonical)
		}
		seen[canonical] = struct{}{}
		parsed = append(parsed, parsedSource{text: canonical, addr: addr})
	}

	for i := range parsed {
		for j := i + 1; j < len(parsed); j++ {
			left, right := parsed[i], parsed[j]
			switch {
			case left.prefix.IsValid() && right.prefix.IsValid():
				if left.prefix.Overlaps(right.prefix) {
					return nil, fmt.Errorf("sources %q and %q overlap", left.text, right.text)
				}
			case left.prefix.IsValid() && right.addr.IsValid():
				if left.prefix.Contains(right.addr) {
					return nil, fmt.Errorf("source %q is already covered by %q", right.text, left.text)
				}
			case left.addr.IsValid() && right.prefix.IsValid():
				if right.prefix.Contains(left.addr) {
					return nil, fmt.Errorf("source %q is already covered by %q", left.text, right.text)
				}
			}
		}
	}

	normalized := make([]string, 0, len(parsed))
	for _, source := range parsed {
		normalized = append(normalized, source.text)
	}
	return normalized, nil
}

func validatePublicSendingAddr(addr netip.Addr) error {
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsPrivate() ||
		addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsMulticast() ||
		addr.IsUnspecified() {
		return fmt.Errorf("must be a public unicast address")
	}
	return nil
}

// ResolveScheduler normalizes scheduler worker settings.
func ResolveScheduler(cfg Scheduler) Scheduler {
	if cfg.Identity.ScanIntervalSeconds <= 0 {
		cfg.Identity.ScanIntervalSeconds = DefaultSchedulerIdentityScan
	}
	if cfg.Identity.ReadyDriftIntervalSeconds <= 0 {
		cfg.Identity.ReadyDriftIntervalSeconds = DefaultSchedulerIdentityDrift
	}
	if cfg.Identity.ReadyDriftJitterSeconds < 0 {
		cfg.Identity.ReadyDriftJitterSeconds = 0
	}
	if cfg.Identity.ReadyDriftJitterSeconds == 0 {
		cfg.Identity.ReadyDriftJitterSeconds = DefaultSchedulerIdentityJitter
	}
	if cfg.Identity.ScanLimit <= 0 {
		cfg.Identity.ScanLimit = DefaultSchedulerIdentityScanLimit
	}
	if cfg.Identity.MaxAttempts <= 0 {
		cfg.Identity.MaxAttempts = DefaultSchedulerIdentityAttempts
	}
	if cfg.Identity.ZitadelMinIntervalMS < 0 {
		cfg.Identity.ZitadelMinIntervalMS = 0
	}
	if cfg.Identity.ZitadelMinIntervalMS == 0 {
		cfg.Identity.ZitadelMinIntervalMS = DefaultSchedulerIdentityZitadelMS
	}
	if cfg.Workflow.LeaseTimeoutSeconds <= 0 {
		cfg.Workflow.LeaseTimeoutSeconds = DefaultSchedulerWorkflowLease
	}
	if strings.TrimSpace(cfg.Probes.Addr) == "" {
		cfg.Probes.Addr = DefaultSchedulerProbeAddr
	}
	return cfg
}

func normalizeStringSlice(values []string) []string {
	normalized := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		normalized = append(normalized, value)
	}
	return normalized
}

// loadConfigFile merges path into k. Development keeps the historical
// convenience of ignoring a missing config.local.yaml; other environments fail
// fast when an explicit config file is missing.
func loadConfigFile(k *koanf.Koanf, path string, optional bool) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if optional {
			return nil
		}
		return fmt.Errorf("config: %q does not exist", path)
	}
	if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
		return fmt.Errorf("config: loading %q: %w", path, err)
	}
	return nil
}

// SecretProvider resolves service-level secret references. It intentionally
// exposes whole-secret reads as well as scalar reads because some service
// secrets, such as TLS material, are multi-field objects.
type SecretProvider interface {
	ReadSecret(ctx context.Context, ref SecretRef, serviceName string) (string, error)
	ReadSecretData(ctx context.Context, path, serviceName string) (map[string]any, error)
}

// NewRuntimeSecretProvider returns the service-level secret provider for the
// current environment. Development uses a local YAML file; all other
// environments use Vault KV v2.
func NewRuntimeSecretProvider(ctx context.Context, boot *Bootstrap) (SecretProvider, error) {
	return NewRuntimeSecretProviderWithVaultClient(ctx, boot, nil)
}

// NewRuntimeSecretProviderWithVaultClient returns the runtime secret provider,
// reusing client for non-development Vault-backed secrets when supplied.
func NewRuntimeSecretProviderWithVaultClient(ctx context.Context, boot *Bootstrap, client *vaultapi.Client) (SecretProvider, error) {
	if boot == nil {
		return nil, fmt.Errorf("config: bootstrap config is nil")
	}
	if boot.Env == "development" {
		path := strings.TrimSpace(boot.LocalSecretFile)
		if path == "" {
			path = "config.local.secrets.yaml"
		}
		return NewLocalSecretProvider(path)
	}
	if client != nil {
		return NewVaultSecretProvider(client, boot.Vault.MountPath), nil
	}
	managed, err := NewManagedVaultClient(ctx, boot)
	if err != nil {
		return nil, err
	}
	return &VaultSecretProvider{client: managed.Client(), mountPath: boot.Vault.MountPath, managed: managed}, nil
}

// VaultSecretProvider reads service-level secrets from Vault KV v2.
type VaultSecretProvider struct {
	client    *vaultapi.Client
	mountPath string
	managed   *ManagedVaultClient
}

// NewVaultSecretProvider returns a Vault KV v2-backed secret provider. The
// client stays owned by the caller; mount defaults apply at read time.
func NewVaultSecretProvider(client *vaultapi.Client, mountPath string) *VaultSecretProvider {
	return &VaultSecretProvider{client: client, mountPath: mountPath}
}

// CloseSecretProvider closes the provider when it owns closeable resources.
// A nil provider or one without Close is a no-op returning nil.
func CloseSecretProvider(provider SecretProvider) error {
	if provider == nil {
		return nil
	}
	closer, ok := provider.(interface{ Close() error })
	if !ok {
		return nil
	}
	return closer.Close()
}

// Close releases the managed Vault client's renewal goroutine, if any. A
// nil provider or unmanaged client is a no-op.
func (p *VaultSecretProvider) Close() error {
	if p == nil || p.managed == nil {
		return nil
	}
	return p.managed.Close()
}

// VaultHealth checks the Vault token validity for readiness reporting. An
// unconfigured provider reports an error.
func (p *VaultSecretProvider) VaultHealth(ctx context.Context) error {
	if p == nil || p.client == nil {
		return fmt.Errorf("vault secret provider is not configured")
	}
	if _, err := p.client.Logical().ReadWithContext(ctx, "auth/token/lookup-self"); err != nil {
		return fmt.Errorf("vault token lookup: %w", err)
	}
	return nil
}

// ReadSecret resolves one templated secret reference to its string value.
// Missing paths or fields return an error.
func (p *VaultSecretProvider) ReadSecret(ctx context.Context, ref SecretRef, serviceName string) (string, error) {
	ref, err := ref.normalized(serviceName)
	if err != nil {
		return "", err
	}
	data, err := p.ReadSecretData(ctx, ref.Path, serviceName)
	if err != nil {
		return "", err
	}
	return secretMapString(data, ref.Field, ref.Path)
}

// ReadSecretData reads the full secret map at a templated Vault path for
// callers that need multiple fields.
func (p *VaultSecretProvider) ReadSecretData(ctx context.Context, path, serviceName string) (map[string]any, error) {
	path = strings.Trim(strings.TrimSpace(strings.ReplaceAll(path, "{service}", strings.TrimSpace(serviceName))), "/")
	if path == "" {
		return nil, fmt.Errorf("vault secret path must be set")
	}
	mount := strings.TrimSpace(p.mountPath)
	if mount == "" {
		mount = "secret"
	}
	return ReadKVv2Secret(ctx, p.client, mount, path)
}

// LocalSecretProvider reads a gitignored development secret file whose shape
// mirrors Vault paths, e.g. services/control-plane/database => dsn.
type LocalSecretProvider struct {
	data map[string]any
	path string
}

// NewLocalSecretProvider loads the gitignored development secret file,
// defaulting to config.local.secrets.yaml. A missing or empty file yields
// an empty provider instead of an error.
func NewLocalSecretProvider(path string) (*LocalSecretProvider, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "config.local.secrets.yaml"
	}
	provider := &LocalSecretProvider{data: map[string]any{}, path: path}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return provider, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: read local secret file %q: %w", path, err)
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return provider, nil
	}
	if err := yamlv3.Unmarshal(b, &provider.data); err != nil {
		return nil, fmt.Errorf("config: parse local secret file %q: %w", path, err)
	}
	return provider, nil
}

// ReadSecret resolves one templated secret reference against the local
// file. Missing paths or fields return an error.
func (p *LocalSecretProvider) ReadSecret(ctx context.Context, ref SecretRef, serviceName string) (string, error) {
	_ = ctx
	ref, err := ref.normalized(serviceName)
	if err != nil {
		return "", err
	}
	data, err := p.ReadSecretData(ctx, ref.Path, serviceName)
	if err != nil {
		return "", err
	}
	return secretMapString(data, ref.Field, ref.Path)
}

// ReadSecretData reads the full secret map at a templated local path for
// callers that need multiple fields.
func (p *LocalSecretProvider) ReadSecretData(ctx context.Context, path, serviceName string) (map[string]any, error) {
	_ = ctx
	path = strings.Trim(strings.TrimSpace(strings.ReplaceAll(path, "{service}", strings.TrimSpace(serviceName))), "/")
	if path == "" {
		return nil, fmt.Errorf("local secret path must be set")
	}
	raw := any(p.data)
	for segment := range strings.SplitSeq(path, "/") {
		segment = strings.TrimSpace(segment)
		if segment == "" {
			continue
		}
		next, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("config: local secret %q is not an object in %s", path, p.path)
		}
		raw, ok = next[segment]
		if !ok {
			return nil, fmt.Errorf("config: local secret %q is missing in %s", path, p.path)
		}
	}
	data, ok := raw.(map[string]any)
	if !ok || data == nil {
		return nil, fmt.Errorf("config: local secret %q is not an object in %s", path, p.path)
	}
	return data, nil
}

func secretMapString(data map[string]any, field, path string) (string, error) {
	raw, ok := data[field]
	if !ok {
		return "", fmt.Errorf("secret field %q missing at %q", field, path)
	}
	switch value := raw.(type) {
	case string:
		value = strings.TrimSpace(value)
		if value == "" {
			return "", fmt.Errorf("secret field %q at %q is empty", field, path)
		}
		return value, nil
	default:
		return "", fmt.Errorf("secret field %q at %q must be a string", field, path)
	}
}

// ResolveDatabaseSecrets fills database credentials from the secret
// provider, rejecting inline secrets that bypass Vault-backed resolution.
func ResolveDatabaseSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg Database) (Database, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if cfg.DSNRef.IsZero() {
		return cfg, fmt.Errorf("db.dsn_ref must be set")
	}
	dsn, err := provider.ReadSecret(ctx, cfg.DSNRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("db.dsn_ref: %w", err)
	}
	cfg.DSN = dsn
	return cfg, nil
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

// ResolveClickHouseSecrets fills ClickHouse credentials from the secret
// provider, rejecting inline secrets that bypass Vault-backed resolution.
func ResolveClickHouseSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg ClickHouse) (ClickHouse, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if cfg.DSNRef.IsZero() {
		return cfg, fmt.Errorf("clickhouse.dsn_ref must be set")
	}
	dsn, err := provider.ReadSecret(ctx, cfg.DSNRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("clickhouse.dsn_ref: %w", err)
	}
	cfg.DSN = dsn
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

// ResolveSMTPEgressSecrets resolves the platform ARC private key and SRS key
// ring used exclusively for forwarded inbound mail.
func ResolveSMTPEgressSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg SMTPEgress) (SMTPEgress, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if cfg.Forwarding.ARC.PrivateKeyRef.IsZero() {
		return cfg, fmt.Errorf("smtp_egress.forwarding.arc.private_key_ref must be set")
	}
	privateKey, err := provider.ReadSecret(ctx, cfg.Forwarding.ARC.PrivateKeyRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("smtp_egress.forwarding.arc.private_key_ref: %w", err)
	}
	cfg.Forwarding.ARC.PrivateKey = privateKey
	if cfg.Forwarding.DSN.PrivateKeyRef.IsZero() {
		return cfg, fmt.Errorf("smtp_egress.forwarding.dsn.private_key_ref must be set")
	}
	dsnPrivateKey, err := provider.ReadSecret(ctx, cfg.Forwarding.DSN.PrivateKeyRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("smtp_egress.forwarding.dsn.private_key_ref: %w", err)
	}
	cfg.Forwarding.DSN.PrivateKey = dsnPrivateKey
	cfg.Forwarding.SRS, err = ResolveHMACKeyRingSecrets(ctx, provider, serviceName, "smtp_egress.forwarding.srs", cfg.Forwarding.SRS)
	if err != nil {
		return cfg, err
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

// controlPlaneServiceName owns the control-plane-only secret references.
// Sibling services load the shared control-plane configuration but have no
// per-service copy of these secrets, so they must not resolve them.
const controlPlaneServiceName = "control-plane"

// ResolveControlPlaneSecrets fills control-plane credentials from the secret
// provider, rejecting inline secrets that bypass Vault-backed resolution.
func ResolveControlPlaneSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg ControlPlane) (ControlPlane, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if !cfg.Auth.IntrospectionSecretRef.IsZero() {
		secret, err := provider.ReadSecret(ctx, cfg.Auth.IntrospectionSecretRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("control_plane.auth.introspection_client_secret_ref: %w", err)
		}
		cfg.Auth.IntrospectionClientSecret = secret
	}
	if !cfg.Zitadel.AdminPATRef.IsZero() {
		pat, err := provider.ReadSecret(ctx, cfg.Zitadel.AdminPATRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("control_plane.zitadel.admin_pat_ref: %w", err)
		}
		cfg.Zitadel.AdminPAT = pat
	}
	if !cfg.RateLimits.Valkey.PasswordRef.IsZero() {
		password, err := provider.ReadSecret(ctx, cfg.RateLimits.Valkey.PasswordRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("control_plane.rate_limits.valkey.password_ref: %w", err)
		}
		cfg.RateLimits.Valkey.Password = password
	}
	// The forwarding-verification and registration secrets belong only to the
	// control-plane service. Sibling services load the same shared config, so
	// resolving these here would make them read a per-service path that does not
	// exist.
	if serviceName == controlPlaneServiceName {
		if cfg.PlatformMail.Enabled && !cfg.PlatformMail.SMTP.UsernameRef.IsZero() {
			username, err := provider.ReadSecret(ctx, cfg.PlatformMail.SMTP.UsernameRef, serviceName)
			if err != nil {
				return cfg, fmt.Errorf("control_plane.platform_mail.smtp.username_ref: %w", err)
			}
			cfg.PlatformMail.SMTP.Username = username
		}
		if cfg.PlatformMail.Enabled && !cfg.PlatformMail.SMTP.PasswordRef.IsZero() {
			password, err := provider.ReadSecret(ctx, cfg.PlatformMail.SMTP.PasswordRef, serviceName)
			if err != nil {
				return cfg, fmt.Errorf("control_plane.platform_mail.smtp.password_ref: %w", err)
			}
			cfg.PlatformMail.SMTP.Password = password
		}
		if cfg.Registration.Enabled && !cfg.Registration.TurnstileSecretRef.IsZero() {
			secret, err := provider.ReadSecret(ctx, cfg.Registration.TurnstileSecretRef, serviceName)
			if err != nil {
				return cfg, fmt.Errorf("control_plane.registration.turnstile_secret_ref: %w", err)
			}
			cfg.Registration.TurnstileSecret = secret
		}
	}
	return cfg, nil
}

// ResolvePaddleBillingSecrets fills Paddle billing credentials from the
// secret provider, rejecting inline secrets that bypass Vault-backed
// resolution.
func ResolvePaddleBillingSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg PaddleBilling) (PaddleBilling, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if !cfg.APIKeyRef.IsZero() {
		apiKey, err := provider.ReadSecret(ctx, cfg.APIKeyRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("paddle.api_key_ref: %w", err)
		}
		cfg.APIKey = apiKey
	}
	if !cfg.WebhookSecretRef.IsZero() {
		secret, err := provider.ReadSecret(ctx, cfg.WebhookSecretRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("paddle.webhook_secret_ref: %w", err)
		}
		cfg.WebhookSecret = secret
	}
	return cfg, nil
}

// ResolveNATSAuthCallout fills unset client notification callout fields with
// defaults and validates the values that bound revocation latency.
func ResolveNATSAuthCallout(cfg NATSAuthCallout) (NATSAuthCallout, error) {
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

	if cfg.FailedAuth.RatePerMinute < 0 {
		return cfg, fmt.Errorf("nats_auth_callout.failed_auth.rate_per_minute must be non-negative")
	}
	if cfg.FailedAuth.RatePerMinute == 0 {
		cfg.FailedAuth.RatePerMinute = DefaultSMTPSubmissionFailedAuthRate
	}
	if cfg.FailedAuth.Burst < 0 {
		return cfg, fmt.Errorf("nats_auth_callout.failed_auth.burst must be non-negative")
	}
	if cfg.FailedAuth.Burst == 0 {
		cfg.FailedAuth.Burst = DefaultSMTPSubmissionFailedAuthBurst
	}
	if cfg.FailedAuth.LockoutSeconds < 0 {
		return cfg, fmt.Errorf("nats_auth_callout.failed_auth.lockout_seconds must be non-negative")
	}
	if cfg.FailedAuth.LockoutSeconds == 0 {
		cfg.FailedAuth.LockoutSeconds = DefaultSMTPSubmissionAuthLockoutSeconds
	}

	if len(cfg.Valkey.Addresses) == 0 {
		cfg.Valkey.Addresses = []string{DefaultSMTPSubmissionSourceAbuseValkeyAddress}
	}
	if strings.TrimSpace(cfg.Valkey.KeyPrefix) == "" {
		cfg.Valkey.KeyPrefix = DefaultNATSAuthCalloutValkeyKeyPrefix
	}
	if strings.TrimSpace(cfg.Valkey.HashTag) == "" {
		cfg.Valkey.HashTag = DefaultNATSAuthCalloutValkeyHashTag
	}
	if cfg.Valkey.ConnectTimeoutSeconds == 0 {
		cfg.Valkey.ConnectTimeoutSeconds = DefaultSMTPSubmissionSourceAbuseValkeyConnect
	}
	return cfg, nil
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
	return cfg, nil
}

// ResolveHMACKeyRingSecrets fills every key's secret in an HMAC ring from
// the provider, keeping the active key ID for signing and the rest for
// verification during rotation.
func ResolveHMACKeyRingSecrets(ctx context.Context, provider SecretProvider, serviceName, label string, ring HMACKeyRing) (HMACKeyRing, error) {
	if provider == nil {
		return ring, fmt.Errorf("config: secret provider is nil")
	}
	for i := range ring.Keys {
		if ring.Keys[i].SecretRef.IsZero() {
			return ring, fmt.Errorf("%s.keys[%d].secret_ref must be set", label, i)
		}
		secret, err := provider.ReadSecret(ctx, ring.Keys[i].SecretRef, serviceName)
		if err != nil {
			return ring, fmt.Errorf("%s.keys[%d].secret_ref: %w", label, i, err)
		}
		ring.Keys[i].Secret = secret
	}
	return ring, nil
}

// ReadTLSSecret reads a TLS certificate and key map from the secret provider
// for service listeners.
func ReadTLSSecret(ctx context.Context, provider SecretProvider, serviceName, path string) (map[string]any, error) {
	if provider == nil {
		return nil, fmt.Errorf("config: secret provider is nil")
	}
	return provider.ReadSecretData(ctx, path, serviceName)
}

func rejectInlineSecrets(cfg App) error {
	var paths []string
	if strings.TrimSpace(cfg.DB.DSN) != "" {
		paths = append(paths, "db.dsn")
	}
	if strings.TrimSpace(cfg.NATS.URL) != "" {
		paths = append(paths, "nats.url")
	}
	if strings.TrimSpace(cfg.NATSAuthCallout.IssuerSeed) != "" {
		paths = append(paths, "nats_auth_callout.issuer_seed")
	}
	if strings.TrimSpace(cfg.NATSAuthCallout.XKeySeed) != "" {
		paths = append(paths, "nats_auth_callout.xkey_seed")
	}
	if strings.TrimSpace(cfg.NATSAuthCallout.Valkey.Password) != "" {
		paths = append(paths, "nats_auth_callout.valkey.password")
	}
	if strings.TrimSpace(cfg.NATS.Username) != "" {
		paths = append(paths, "nats.username")
	}
	if strings.TrimSpace(cfg.NATS.Password) != "" {
		paths = append(paths, "nats.password")
	}
	if strings.TrimSpace(cfg.NATSTier.URL) != "" {
		paths = append(paths, "nats_client_tier.url")
	}
	if strings.TrimSpace(cfg.NATSTier.Username) != "" {
		paths = append(paths, "nats_client_tier.username")
	}
	if strings.TrimSpace(cfg.NATSTier.Password) != "" {
		paths = append(paths, "nats_client_tier.password")
	}
	if strings.TrimSpace(cfg.ClickHouse.DSN) != "" {
		paths = append(paths, "clickhouse.dsn")
	}
	if strings.TrimSpace(cfg.Etcd.Password) != "" {
		paths = append(paths, "etcd.password")
	}
	if cfg.Rspamd.ControllerPassword != "" {
		paths = append(paths, "rspamd.controller_password")
	}
	if strings.TrimSpace(cfg.SMTPSubmission.ReputationThrottle.Valkey.Password) != "" {
		paths = append(paths, "smtp_submission.reputation_throttle.valkey.password")
	}
	if strings.TrimSpace(cfg.SMTPSubmission.SourceAbuse.Valkey.Password) != "" {
		paths = append(paths, "smtp_submission.source_abuse.valkey.password")
	}
	if strings.TrimSpace(cfg.SMTPMTA.RateLimits.Valkey.Password) != "" {
		paths = append(paths, "smtp_mta.rate_limits.valkey.password")
	}
	for i, key := range cfg.SMTPMTA.Forwarding.SRS.Keys {
		if strings.TrimSpace(key.Secret) != "" {
			paths = append(paths, "smtp_mta.forwarding.srs.keys["+strconv.Itoa(i)+"].secret")
		}
	}
	if strings.TrimSpace(cfg.SMTPEgress.Forwarding.ARC.PrivateKey) != "" {
		paths = append(paths, "smtp_egress.forwarding.arc.private_key")
	}
	if strings.TrimSpace(cfg.SMTPEgress.Forwarding.DSN.PrivateKey) != "" {
		paths = append(paths, "smtp_egress.forwarding.dsn.private_key")
	}
	for i, key := range cfg.SMTPEgress.Forwarding.SRS.Keys {
		if strings.TrimSpace(key.Secret) != "" {
			paths = append(paths, "smtp_egress.forwarding.srs.keys["+strconv.Itoa(i)+"].secret")
		}
	}
	if strings.TrimSpace(cfg.ControlPlane.Auth.IntrospectionClientSecret) != "" {
		paths = append(paths, "control_plane.auth.introspection_client_secret")
	}
	if strings.TrimSpace(cfg.ControlPlane.Zitadel.AdminPAT) != "" {
		paths = append(paths, "control_plane.zitadel.admin_pat")
	}
	if strings.TrimSpace(cfg.ControlPlane.RateLimits.Valkey.Password) != "" {
		paths = append(paths, "control_plane.rate_limits.valkey.password")
	}
	if strings.TrimSpace(cfg.ControlPlane.PlatformMail.SMTP.Username) != "" {
		paths = append(paths, "control_plane.platform_mail.smtp.username")
	}
	if strings.TrimSpace(cfg.ControlPlane.PlatformMail.SMTP.Password) != "" {
		paths = append(paths, "control_plane.platform_mail.smtp.password")
	}
	if strings.TrimSpace(cfg.ControlPlane.Registration.TurnstileSecret) != "" {
		paths = append(paths, "control_plane.registration.turnstile_secret")
	}
	if strings.TrimSpace(cfg.Paddle.APIKey) != "" {
		paths = append(paths, "paddle.api_key")
	}
	if strings.TrimSpace(cfg.Paddle.WebhookSecret) != "" {
		paths = append(paths, "paddle.webhook_secret")
	}
	for i, key := range cfg.RawMessage.Signing.Keys {
		if strings.TrimSpace(key.Secret) != "" {
			paths = append(paths, "raw_message.signing.keys["+strconv.Itoa(i)+"].secret")
		}
	}
	for i, key := range cfg.MailNotify.Signing.Keys {
		if strings.TrimSpace(key.Secret) != "" {
			paths = append(paths, "mail_notify.signing.keys["+strconv.Itoa(i)+"].secret")
		}
	}
	for i, key := range cfg.SMTPFeedback.OneClick.Signing.Keys {
		if strings.TrimSpace(key.Secret) != "" {
			paths = append(paths, "smtp_feedback.one_click.signing.keys["+strconv.Itoa(i)+"].secret")
		}
	}
	if len(paths) > 0 {
		return fmt.Errorf("config: inline secrets are not allowed; use secret refs for %s", strings.Join(paths, ", "))
	}
	return nil
}

// ManagedVaultClient owns a Vault API client and, for AppRole authentication,
// keeps the token usable by renewing it or re-authenticating before the lease
// reaches its grace window.
type ManagedVaultClient struct {
	client *vaultapi.Client
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// NewManagedVaultClient connects to Vault with AppRole, renewing the token
// in the background. Without a role ID it returns a plain token client with
// no renewal. The caller owns Close.
func NewManagedVaultClient(ctx context.Context, boot *Bootstrap) (*ManagedVaultClient, error) {
	if boot == nil {
		return nil, fmt.Errorf("config: bootstrap config is nil")
	}
	if err := validateVaultAuth(boot.Env, boot.Vault); err != nil {
		return nil, err
	}

	client, err := vaultapi.NewClient(vaultapi.DefaultConfig())
	if err != nil {
		return nil, fmt.Errorf("creating vault client: %w", err)
	}

	roleID := strings.TrimSpace(boot.Vault.RoleID)
	if roleID == "" {
		done := make(chan struct{})
		close(done)
		return &ManagedVaultClient{client: client, done: done}, nil
	}

	secret, err := loginAppRoleSecret(ctx, client, roleID, strings.TrimSpace(boot.Vault.SecretID))
	if err != nil {
		return nil, err
	}
	requireRenewable := !strings.EqualFold(strings.TrimSpace(boot.Env), "development")
	if err := validateManagedAppRoleSecret(secret, requireRenewable); err != nil {
		return nil, err
	}
	client.SetToken(secret.Auth.ClientToken)

	renewCtx, cancel := context.WithCancel(ctx)
	managed := &ManagedVaultClient{
		client: client,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	go managed.runAppRoleLifetime(renewCtx, boot.Vault, secret, requireRenewable)
	return managed, nil
}

// Client returns the underlying Vault API client, or nil when unset.
func (m *ManagedVaultClient) Client() *vaultapi.Client {
	if m == nil {
		return nil
	}
	return m.client
}

// Close stops token renewal and releases the managed Vault client. A nil
// client is a no-op.
func (m *ManagedVaultClient) Close() error {
	if m == nil {
		return nil
	}
	m.once.Do(func() {
		if m.cancel != nil {
			m.cancel()
		}
	})
	if m.done != nil {
		<-m.done
	}
	return nil
}

func (m *ManagedVaultClient) runAppRoleLifetime(ctx context.Context, vc VaultBoot, initial *vaultapi.Secret, requireRenewable bool) {
	defer close(m.done)

	secret := initial
	retryDelay := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if secret == nil || secret.Auth == nil || strings.TrimSpace(secret.Auth.ClientToken) == "" {
			next, ok := m.retryAppRoleLogin(ctx, vc, retryDelay, requireRenewable)
			if !ok {
				return
			}
			secret = next
			retryDelay = time.Second
		}

		watcher, err := m.client.NewLifetimeWatcher(&vaultapi.LifetimeWatcherInput{
			Secret:    secret,
			Increment: vc.RenewIncrementSeconds,
		})
		if err != nil {
			next, ok := m.retryAppRoleLogin(ctx, vc, retryDelay, requireRenewable)
			if !ok {
				return
			}
			secret = next
			retryDelay = nextVaultRetryDelay(retryDelay)
			continue
		}

		go watcher.Start()
		for {
			select {
			case <-ctx.Done():
				watcher.Stop()
				return
			case <-watcher.RenewCh():
				retryDelay = time.Second
				continue
			case doneErr := <-watcher.DoneCh():
				// Renewal stopped. The reason is deliberately not used: this branch
				// re-authenticates unconditionally, and the type has no logger to
				// report it to.
				_ = doneErr
				watcher.Stop()
				next, ok := m.retryAppRoleLogin(ctx, vc, retryDelay, requireRenewable)
				if !ok {
					return
				}
				secret = next
				retryDelay = time.Second
			}
			break
		}
	}
}

func (m *ManagedVaultClient) retryAppRoleLogin(ctx context.Context, vc VaultBoot, delay time.Duration, requireRenewable bool) (*vaultapi.Secret, bool) {
	for {
		if ctx.Err() != nil {
			return nil, false
		}
		secret, err := loginAppRoleSecret(ctx, m.client, strings.TrimSpace(vc.RoleID), strings.TrimSpace(vc.SecretID))
		if err == nil {
			if err := validateManagedAppRoleSecret(secret, requireRenewable); err != nil {
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return nil, false
				case <-timer.C:
					delay = nextVaultRetryDelay(delay)
				}
				continue
			}
			m.client.SetToken(secret.Auth.ClientToken)
			return secret, true
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, false
		case <-timer.C:
			delay = nextVaultRetryDelay(delay)
		}
	}
}

func validateManagedAppRoleSecret(secret *vaultapi.Secret, requireRenewable bool) error {
	if secret == nil || secret.Auth == nil {
		return fmt.Errorf("approle login returned no auth info")
	}
	if secret.Auth.LeaseDuration <= 0 {
		return fmt.Errorf("approle login returned a token without a lease duration")
	}
	if requireRenewable && !secret.Auth.Renewable {
		return fmt.Errorf("approle login returned a non-renewable token")
	}
	return nil
}

func nextVaultRetryDelay(delay time.Duration) time.Duration {
	if delay <= 0 {
		return time.Second
	}
	delay *= 2
	if delay > 30*time.Second {
		return 30 * time.Second
	}
	return delay
}

func validateVaultAuth(envName string, vc VaultBoot) error {
	roleID := strings.TrimSpace(vc.RoleID)
	secretID := strings.TrimSpace(vc.SecretID)
	if roleID == "" && secretID != "" {
		return fmt.Errorf("config: VAULT_SECRET_ID requires VAULT_ROLE_ID")
	}
	if roleID != "" && secretID == "" {
		return fmt.Errorf("config: VAULT_SECRET_ID must be set when VAULT_ROLE_ID is set")
	}
	if roleID == "" && !strings.EqualFold(strings.TrimSpace(envName), "development") {
		return fmt.Errorf("config: VAULT_ROLE_ID and VAULT_SECRET_ID must be set when APP_ENV is not development")
	}
	if vc.RenewIncrementSeconds < 0 {
		return fmt.Errorf("config: VAULT_RENEW_INCREMENT_SECONDS must be non-negative")
	}
	return nil
}

// NewVaultClient authenticates a Vault API client using the supplied bootstrap
// parameters. Prefer NewManagedVaultClient for long-running services.
func NewVaultClient(ctx context.Context, vc VaultBoot) (*vaultapi.Client, error) {
	client, err := vaultapi.NewClient(vaultapi.DefaultConfig())
	if err != nil {
		return nil, fmt.Errorf("creating vault client: %w", err)
	}

	if vc.RoleID != "" {
		secret, err := loginAppRoleSecret(ctx, client, strings.TrimSpace(vc.RoleID), strings.TrimSpace(vc.SecretID))
		if err != nil {
			return nil, err
		}
		client.SetToken(secret.Auth.ClientToken)
	}

	return client, nil
}

// ReadKVv2Secret reads a KV v2 secret and returns the raw data map.
func ReadKVv2Secret(ctx context.Context, client *vaultapi.Client, mountPath, secretPath string) (map[string]any, error) {
	if secretPath == "" {
		return nil, fmt.Errorf("vault secret path must be set")
	}

	mount := mountPath
	if mount == "" {
		mount = "secret"
	}

	secret, err := client.KVv2(mount).Get(ctx, secretPath)
	if err != nil {
		return nil, fmt.Errorf("reading kv2 %s: %w", mount, secrets.WrapReadError(secretPath, err))
	}
	if secret == nil || secret.Data == nil {
		return nil, fmt.Errorf("vault secret at %s/%s is empty: %w", mount, secretPath, secrets.ErrInvalid)
	}

	return secret.Data, nil
}

// loginAppRoleSecret performs an AppRole login and returns the auth secret.
func loginAppRoleSecret(ctx context.Context, client *vaultapi.Client, roleID, secretID string) (*vaultapi.Secret, error) {
	roleID = strings.TrimSpace(roleID)
	secretID = strings.TrimSpace(secretID)
	if roleID == "" {
		return nil, fmt.Errorf("approle login: role_id is required")
	}
	if secretID == "" {
		return nil, fmt.Errorf("approle login: secret_id is required")
	}
	data := map[string]any{
		"role_id":   roleID,
		"secret_id": secretID,
	}
	resp, err := client.Logical().WriteWithContext(ctx, "auth/approle/login", data)
	if err != nil {
		return nil, fmt.Errorf("approle login: %w", err)
	}
	if resp == nil || resp.Auth == nil {
		return nil, fmt.Errorf("approle login returned no auth info")
	}
	if strings.TrimSpace(resp.Auth.ClientToken) == "" {
		return nil, fmt.Errorf("approle login returned an empty client token")
	}
	return resp, nil
}
