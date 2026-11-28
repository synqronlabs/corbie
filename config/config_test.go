package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	vaultapi "github.com/hashicorp/vault/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadBootstrap_Defaults(t *testing.T) {
	// Skip if APP_* vars are set in the environment — we can't unset them
	// safely with t.Setenv (which sets rather than unsets).
	for _, key := range []string{"APP_ENV", "APP_SERVICE_NAME", "APP_LOG_LEVEL"} {
		if _, ok := os.LookupEnv(key); ok {
			t.Skipf("skipping: %s is set in environment", key)
		}
	}

	b, err := LoadBootstrap()
	require.NoError(t, err)

	assert.Equal(t, "development", b.Env)
	assert.Equal(t, "info", b.LogLevel)
	assert.Equal(t, "secret", b.Vault.MountPath)
}

func TestLoadBootstrap_EnvOverrides(t *testing.T) {
	t.Setenv("APP_ENV", "staging")
	t.Setenv("APP_SERVICE_NAME", "test-svc")
	t.Setenv("APP_LOG_LEVEL", "debug")
	t.Setenv("VAULT_ROLE_ID", "role-123")
	t.Setenv("VAULT_SECRET_ID", "secret-123")
	t.Setenv("VAULT_RENEW_INCREMENT_SECONDS", "120")

	b, err := LoadBootstrap()
	require.NoError(t, err)

	assert.Equal(t, "staging", b.Env)
	assert.Equal(t, "test-svc", b.ServiceName)
	assert.Equal(t, "debug", b.LogLevel)
	assert.Equal(t, "role-123", b.Vault.RoleID)
	assert.Equal(t, "secret-123", b.Vault.SecretID)
	assert.Equal(t, 120, b.Vault.RenewIncrementSeconds)
}

func TestValidateVaultAuth(t *testing.T) {
	tests := []struct {
		name    string
		env     string
		vault   VaultBoot
		wantErr string
	}{
		{
			name: "development allows sdk token fallback",
			env:  "development",
		},
		{
			name:    "non-development requires approle",
			env:     "staging",
			vault:   VaultBoot{},
			wantErr: "VAULT_ROLE_ID and VAULT_SECRET_ID must be set",
		},
		{
			name:    "role id requires secret id",
			env:     "production",
			vault:   VaultBoot{RoleID: "role"},
			wantErr: "VAULT_SECRET_ID must be set",
		},
		{
			name:    "secret id requires role id",
			env:     "production",
			vault:   VaultBoot{SecretID: "secret"},
			wantErr: "VAULT_SECRET_ID requires VAULT_ROLE_ID",
		},
		{
			name:    "negative renewal increment rejected",
			env:     "production",
			vault:   VaultBoot{RoleID: "role", SecretID: "secret", RenewIncrementSeconds: -1},
			wantErr: "VAULT_RENEW_INCREMENT_SECONDS must be non-negative",
		},
		{
			name:  "non-development accepts approle",
			env:   "production",
			vault: VaultBoot{RoleID: "role", SecretID: "secret"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateVaultAuth(tt.env, tt.vault)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestNewManagedVaultClient_DevelopmentTokenFallback(t *testing.T) {
	client, err := NewManagedVaultClient(context.Background(), &Bootstrap{
		Env:   "development",
		Vault: VaultBoot{MountPath: "secret"},
	})
	require.NoError(t, err)
	require.NotNil(t, client.Client())
	require.NoError(t, client.Close())
	require.NoError(t, client.Close())
}

func TestValidateManagedAppRoleSecret(t *testing.T) {
	require.NoError(t, validateManagedAppRoleSecret(&vaultapi.Secret{Auth: &vaultapi.SecretAuth{
		ClientToken:   "token",
		LeaseDuration: 3600,
		Renewable:     true,
	}}, true))

	err := validateManagedAppRoleSecret(&vaultapi.Secret{Auth: &vaultapi.SecretAuth{
		ClientToken:   "token",
		LeaseDuration: 3600,
		Renewable:     false,
	}}, true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-renewable")

	err = validateManagedAppRoleSecret(&vaultapi.Secret{Auth: &vaultapi.SecretAuth{
		ClientToken:   "token",
		LeaseDuration: 0,
		Renewable:     true,
	}}, true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "without a lease duration")
}

func TestLoad_Development_WithLocalFile(t *testing.T) {
	t.Setenv("APP_ENV", "development")

	dir := t.TempDir()
	localFile := filepath.Join(dir, "config.local.yaml")
	err := os.WriteFile(localFile, []byte(
		"db:\n"+
			"  dsn_ref:\n"+
			"    path: \"services/{service}/database\"\n"+
			"    field: \"dsn\"\n"+
			"nats:\n"+
			"  url_ref:\n"+
			"    path: \"services/{service}/nats\"\n"+
			"    field: \"url\"\n"+
			"  username_ref:\n"+
			"    path: \"services/{service}/nats\"\n"+
			"    field: \"username\"\n"+
			"  password_ref:\n"+
			"    path: \"services/{service}/nats\"\n"+
			"    field: \"password\"\n"+
			"  inbox_prefix: \"_INBOX.mxraven.{service}\"\n"+
			"  tls_ca_file: \"/var/run/mxraven/nats/ca.crt\"\n"+
			"  tls_server_name: \"nats.staging.internal\"\n"+
			"clickhouse:\n"+
			"  dsn_ref:\n"+
			"    path: \"services/{service}/clickhouse\"\n"+
			"    field: \"dsn\"\n"+
			"  database: \"mxraven_ledger\"\n"+
			"etcd:\n"+
			"  endpoints:\n"+
			"    - \"http://localhost:12379\"\n"+
			"    - \"http://localhost:22379\"\n"+
			"  dial_timeout_seconds: 7\n"+
			"  dns_path_prefix: \"/mxraven-dns\"\n"+
			"message_spool:\n"+
			"  root_path: \"/tmp/mxraven-spool\"\n"+
			"  work_root_path: \"/tmp/mxraven-work\"\n"+
			"smtp_submission:\n"+
			"  domain: \"submission.example.test\"\n"+
			"  addr: \":2587\"\n"+
			"  tls:\n"+
			"    secret_path: \"dev/services/smtp-submission/tls\"\n"+
			"    refresh_interval_seconds: 45\n"+
			"  source_abuse:\n"+
			"    enabled: true\n"+
			"    backend: \"valkey\"\n"+
			"    valkey:\n"+
			"      addresses: [\"valkey-a:6379\", \"valkey-b:6379\"]\n"+
			"      key_prefix: \"submission-source\"\n"+
			"    session_rate_per_minute: 30\n"+
			"    session_burst: 8\n"+
			"    max_concurrent_sessions: 4\n"+
			"    failed_auth_rate_per_minute: 6\n"+
			"    failed_auth_burst: 3\n"+
			"    auth_lockout_seconds: 90\n"+
			"    reservation_ttl_seconds: 180\n"+
			"  reputation_throttle:\n"+
			"    enabled: true\n"+
			"    backend: \"valkey\"\n"+
			"    valkey:\n"+
			"      addresses: [\"valkey-a:6379\", \"valkey-b:6379\"]\n"+
			"      key_prefix: \"submission-throttle\"\n"+
			"    reservation_ttl_seconds: 120\n"+
			"smtp_mta:\n"+
			"  domain: \"mx.example.test\"\n"+
			"  addr: \":2525\"\n"+
			"  tls:\n"+
			"    secret_path: \"dev/services/smtp-mta/tls\"\n"+
			"    refresh_interval_seconds: 60\n"+
			"smtp_egress:\n"+
			"  consume_smarthost: false\n"+
			"rspamd:\n"+
			"  enabled: true\n"+
			"  addr: \"http://localhost:21332\"\n"+
			"  controller_addr: \"http://localhost:21334\"\n"+
			"  timeout_seconds: 12\n"+
			"control_plane:\n"+
			"  addr: \":18080\"\n"+
			"  dns:\n"+
			"    platform_zone: \"dns.example.test\"\n"+
			"    inbound_smtp_hostname: \"smtp.example.test\"\n"+
			"    authorized_sending_sources: [\"192.0.2.10\"]\n"+
			"    record_ttl_seconds: 600\n"+
			"  auth:\n"+
			"    enabled: true\n"+
			"    issuer: \"https://id.example.test/realms/mxraven\"\n"+
			"    audiences:\n"+
			"      - \"control-plane\"\n"+
			"      - \"mxraven-ui\"\n"+
			"    interactive_client_ids:\n"+
			"      - \"mxraven-ui\"\n"+
			"    allowed_algorithms:\n"+
			"      - \"RS256\"\n"+
			"      - \"PS256\"\n"+
			"    clock_skew_seconds: 45\n"+
			"    refresh_interval_seconds: 120\n"+
			"    refresh_timeout_seconds: 15\n"+
			"  zitadel:\n"+
			"    base_url: \"https://id.example.test\"\n"+
			"    admin_pat_ref:\n"+
			"      path: \"services/{service}/zitadel\"\n"+
			"      field: \"admin_pat\"\n"+
			"    mxraven_project_id: \"project-123\"\n"+
			"    tenant_role_keys: [\"tenant.read\", \"tenant.write\"]\n"+
			"    timeout_seconds: 25\n"+
			"scheduler:\n"+
			"  probes:\n"+
			"    addr: \":18082\"\n"+
			"  identity:\n"+
			"    scan_interval_seconds: 30\n"+
			"    ready_drift_interval_seconds: 3600\n"+
			"    ready_drift_jitter_seconds: 120\n"+
			"    scan_limit: 25\n"+
			"    max_attempts: 4\n"+
			"    zitadel_min_interval_ms: 50\n",
	), 0o600)
	require.NoError(t, err)

	cfg, err := Load(context.Background(), localFile)
	require.NoError(t, err)

	assert.Equal(t, "development", cfg.Env)
	assert.Empty(t, cfg.DB.DSN)
	assert.Equal(t, SecretRef{Path: "services/{service}/database", Field: "dsn"}, cfg.DB.DSNRef)
	assert.Empty(t, cfg.NATS.URL)
	assert.Equal(t, SecretRef{Path: "services/{service}/nats", Field: "url"}, cfg.NATS.URLRef)
	assert.Equal(t, SecretRef{Path: "services/{service}/nats", Field: "username"}, cfg.NATS.UsernameRef)
	assert.Equal(t, SecretRef{Path: "services/{service}/nats", Field: "password"}, cfg.NATS.PasswordRef)
	assert.Equal(t, "_INBOX.mxraven.{service}", cfg.NATS.InboxPrefix)
	assert.Equal(t, "/var/run/mxraven/nats/ca.crt", cfg.NATS.TLSCAFile)
	assert.Equal(t, "nats.staging.internal", cfg.NATS.TLSServerName)
	assert.Empty(t, cfg.ClickHouse.DSN)
	assert.Equal(t, SecretRef{Path: "services/{service}/clickhouse", Field: "dsn"}, cfg.ClickHouse.DSNRef)
	assert.Equal(t, "mxraven_ledger", cfg.ClickHouse.Database)
	assert.Equal(t, []string{"http://localhost:12379", "http://localhost:22379"}, cfg.Etcd.Endpoints)
	assert.Equal(t, 7, cfg.Etcd.DialTimeoutSeconds)
	assert.Equal(t, "/mxraven-dns", cfg.Etcd.DNSPathPrefix)
	assert.Equal(t, "/tmp/mxraven-spool", cfg.MessageSpool.RootPath)
	assert.Equal(t, "/tmp/mxraven-work", cfg.MessageSpool.WorkRootPath)
	assert.Equal(t, "submission.example.test", cfg.SMTPSubmission.Domain)
	assert.Equal(t, ":2587", cfg.SMTPSubmission.Addr)
	assert.Equal(t, "dev/services/smtp-submission/tls", cfg.SMTPSubmission.TLS.SecretPath)
	assert.Equal(t, 45, cfg.SMTPSubmission.TLS.RefreshIntervalSeconds)
	assert.True(t, cfg.SMTPSubmission.HeaderFixups.Enabled)
	assert.True(t, cfg.SMTPSubmission.SourceAbuse.Enabled)
	assert.Equal(t, "valkey", cfg.SMTPSubmission.SourceAbuse.Backend)
	assert.Equal(t, []string{"valkey-a:6379", "valkey-b:6379"}, cfg.SMTPSubmission.SourceAbuse.Valkey.Addresses)
	assert.Equal(t, "submission-source", cfg.SMTPSubmission.SourceAbuse.Valkey.KeyPrefix)
	assert.Equal(t, 30.0, cfg.SMTPSubmission.SourceAbuse.SessionRatePerMinute)
	assert.Equal(t, 8, cfg.SMTPSubmission.SourceAbuse.SessionBurst)
	assert.Equal(t, 4, cfg.SMTPSubmission.SourceAbuse.MaxConcurrentSessions)
	assert.Equal(t, 6.0, cfg.SMTPSubmission.SourceAbuse.FailedAuthRatePerMinute)
	assert.Equal(t, 3, cfg.SMTPSubmission.SourceAbuse.FailedAuthBurst)
	assert.Equal(t, 90, cfg.SMTPSubmission.SourceAbuse.AuthLockoutSeconds)
	assert.Equal(t, 180, cfg.SMTPSubmission.SourceAbuse.ReservationTTLSeconds)
	assert.True(t, cfg.SMTPSubmission.ReputationThrottle.Enabled)
	assert.Equal(t, "valkey", cfg.SMTPSubmission.ReputationThrottle.Backend)
	assert.Equal(t, []string{"valkey-a:6379", "valkey-b:6379"}, cfg.SMTPSubmission.ReputationThrottle.Valkey.Addresses)
	assert.Equal(t, "submission-throttle", cfg.SMTPSubmission.ReputationThrottle.Valkey.KeyPrefix)
	assert.Equal(t, 120, cfg.SMTPSubmission.ReputationThrottle.ReservationTTLSeconds)
	assert.Equal(t, "mx.example.test", cfg.SMTPMTA.Domain)
	assert.Equal(t, ":2525", cfg.SMTPMTA.Addr)
	assert.False(t, cfg.SMTPEgress.ConsumeSmarthost)
	assert.Equal(t, "dev/services/smtp-mta/tls", cfg.SMTPMTA.TLS.SecretPath)
	assert.Equal(t, 60, cfg.SMTPMTA.TLS.RefreshIntervalSeconds)
	assert.True(t, cfg.Rspamd.Enabled)
	assert.Equal(t, "http://localhost:21332", cfg.Rspamd.Addr)
	assert.Equal(t, "http://localhost:21334", cfg.Rspamd.ControllerAddr)
	assert.Equal(t, 12, cfg.Rspamd.TimeoutSeconds)
	assert.Equal(t, ":18080", cfg.ControlPlane.Addr)
	assert.Equal(t, "dns.example.test", cfg.ControlPlane.DNS.PlatformZone)
	assert.Equal(t, "smtp.example.test", cfg.ControlPlane.DNS.InboundSMTPHostname)
	assert.Equal(t, []string{"192.0.2.10"}, cfg.ControlPlane.DNS.AuthorizedSendingSources)
	assert.Equal(t, 600, cfg.ControlPlane.DNS.RecordTTLSeconds)
	assert.True(t, cfg.ControlPlane.Auth.Enabled)
	assert.Equal(t, "https://id.example.test/realms/mxraven", cfg.ControlPlane.Auth.Issuer)
	assert.Equal(t, []string{"control-plane", "mxraven-ui"}, cfg.ControlPlane.Auth.Audiences)
	assert.Equal(t, []string{"mxraven-ui"}, cfg.ControlPlane.Auth.InteractiveClientIDs)
	assert.Equal(t, []string{"RS256", "PS256"}, cfg.ControlPlane.Auth.AllowedAlgorithms)
	assert.Equal(t, 45, cfg.ControlPlane.Auth.ClockSkewSeconds)
	assert.Equal(t, 120, cfg.ControlPlane.Auth.RefreshIntervalSeconds)
	assert.Equal(t, 15, cfg.ControlPlane.Auth.RefreshTimeoutSeconds)
	assert.Equal(t, "https://id.example.test", cfg.ControlPlane.Zitadel.BaseURL)
	assert.Empty(t, cfg.ControlPlane.Zitadel.AdminPAT)
	assert.Equal(t, SecretRef{Path: "services/{service}/zitadel", Field: "admin_pat"}, cfg.ControlPlane.Zitadel.AdminPATRef)
	assert.Equal(t, "project-123", cfg.ControlPlane.Zitadel.MxRavenProjectID)
	assert.Equal(t, []string{"tenant.read", "tenant.write"}, cfg.ControlPlane.Zitadel.TenantRoleKeys)
	assert.Equal(t, 25, cfg.ControlPlane.Zitadel.TimeoutSeconds)
	assert.Equal(t, 30, cfg.Scheduler.Identity.ScanIntervalSeconds)
	assert.Equal(t, 3600, cfg.Scheduler.Identity.ReadyDriftIntervalSeconds)
	assert.Equal(t, 120, cfg.Scheduler.Identity.ReadyDriftJitterSeconds)
	assert.EqualValues(t, 25, cfg.Scheduler.Identity.ScanLimit)
	assert.EqualValues(t, 4, cfg.Scheduler.Identity.MaxAttempts)
	assert.Equal(t, 50, cfg.Scheduler.Identity.ZitadelMinIntervalMS)
	assert.Equal(t, ":18082", cfg.Scheduler.Probes.Addr)

	// App defaults should still be applied.
	assert.Equal(t, 25, cfg.DB.MaxOpenConns)
	assert.Equal(t, 10, cfg.NATS.ConnectTimeout)
}

func TestLoad_Development_MissingLocalFile(t *testing.T) {
	t.Setenv("APP_ENV", "development")

	// Non-existent file should be silently ignored.
	cfg, err := Load(context.Background(), "/tmp/nonexistent-config-file.yaml")
	require.NoError(t, err)

	assert.Equal(t, "development", cfg.Env)
	assert.Empty(t, cfg.DB.DSN)
	assert.Equal(t, 25, cfg.DB.MaxOpenConns)
	assert.Equal(t, DefaultClickHouseDatabase, cfg.ClickHouse.Database)
	assert.Equal(t, []string{"http://localhost:2379"}, cfg.Etcd.Endpoints)
	assert.Equal(t, 5, cfg.Etcd.DialTimeoutSeconds)
	assert.Equal(t, "/skydns", cfg.Etcd.DNSPathPrefix)
	assert.Equal(t, DefaultMessageSpoolRoot, cfg.MessageSpool.RootPath)
	assert.Equal(t, DefaultMessageSpoolWorkRoot, cfg.MessageSpool.WorkRootPath)
	assert.Equal(t, "localhost", cfg.SMTPSubmission.Domain)
	assert.Equal(t, ":587", cfg.SMTPSubmission.Addr)
	assert.Equal(t, DefaultSMTPSubmissionProbeAddr, cfg.SMTPSubmission.Probes.Addr)
	assert.Equal(t, "services/smtp-submission/tls", cfg.SMTPSubmission.TLS.SecretPath)
	assert.Equal(t, DefaultSMTPTLSRefreshIntervalSeconds, cfg.SMTPSubmission.TLS.RefreshIntervalSeconds)
	assert.True(t, cfg.SMTPSubmission.SourceAbuse.Enabled)
	assert.Equal(t, DefaultSMTPSubmissionSourceAbuseBackend, cfg.SMTPSubmission.SourceAbuse.Backend)
	assert.Equal(t, []string{DefaultSMTPSubmissionSourceAbuseValkeyAddress}, cfg.SMTPSubmission.SourceAbuse.Valkey.Addresses)
	assert.Equal(t, DefaultSMTPSubmissionSourceAbuseValkeyKeyPrefix, cfg.SMTPSubmission.SourceAbuse.Valkey.KeyPrefix)
	assert.Equal(t, DefaultSMTPSubmissionSourceSessionRate, cfg.SMTPSubmission.SourceAbuse.SessionRatePerMinute)
	assert.Equal(t, DefaultSMTPSubmissionSourceSessionBurst, cfg.SMTPSubmission.SourceAbuse.SessionBurst)
	assert.Equal(t, DefaultSMTPSubmissionSourceMaxConcurrency, cfg.SMTPSubmission.SourceAbuse.MaxConcurrentSessions)
	assert.Equal(t, DefaultSMTPSubmissionFailedAuthRate, cfg.SMTPSubmission.SourceAbuse.FailedAuthRatePerMinute)
	assert.Equal(t, DefaultSMTPSubmissionFailedAuthBurst, cfg.SMTPSubmission.SourceAbuse.FailedAuthBurst)
	assert.Equal(t, DefaultSMTPSubmissionAuthLockoutSeconds, cfg.SMTPSubmission.SourceAbuse.AuthLockoutSeconds)
	assert.Equal(t, DefaultSMTPSubmissionSourceReservationTTL, cfg.SMTPSubmission.SourceAbuse.ReservationTTLSeconds)
	assert.False(t, cfg.SMTPSubmission.ReputationThrottle.Enabled)
	assert.Equal(t, DefaultSMTPSubmissionThrottleBackend, cfg.SMTPSubmission.ReputationThrottle.Backend)
	assert.Equal(t, []string{DefaultSMTPSubmissionThrottleValkeyAddress}, cfg.SMTPSubmission.ReputationThrottle.Valkey.Addresses)
	assert.Equal(t, DefaultSMTPSubmissionThrottleValkeyKeyPrefix, cfg.SMTPSubmission.ReputationThrottle.Valkey.KeyPrefix)
	assert.Equal(t, DefaultSMTPSubmissionThrottleReservationTTL, cfg.SMTPSubmission.ReputationThrottle.ReservationTTLSeconds)
	assert.Equal(t, "localhost", cfg.SMTPMTA.Domain)
	assert.Equal(t, ":25", cfg.SMTPMTA.Addr)
	assert.Equal(t, DefaultSMTPMTAProbeAddr, cfg.SMTPMTA.Probes.Addr)
	assert.Equal(t, "services/smtp-mta/tls", cfg.SMTPMTA.TLS.SecretPath)
	assert.Equal(t, DefaultSMTPTLSRefreshIntervalSeconds, cfg.SMTPMTA.TLS.RefreshIntervalSeconds)
	assert.True(t, cfg.SMTPMTA.RateLimits.Enabled)
	assert.Equal(t, DefaultSMTPMTARateLimitBackend, cfg.SMTPMTA.RateLimits.Backend)
	assert.Equal(t, []string{DefaultSMTPMTARateLimitValkeyAddress}, cfg.SMTPMTA.RateLimits.Valkey.Addresses)
	assert.Equal(t, DefaultSMTPMTARateLimitValkeyKeyPrefix, cfg.SMTPMTA.RateLimits.Valkey.KeyPrefix)
	assert.Equal(t, DefaultSMTPMTARateLimitMessageRatePerMinute, cfg.SMTPMTA.RateLimits.DefaultPolicy.MessageRatePerMinute)
	assert.Equal(t, DefaultSMTPMTARateLimitRecipientRatePerMinute, cfg.SMTPMTA.RateLimits.DefaultPolicy.RecipientRatePerMinute)
	assert.Equal(t, DefaultSMTPMTARateLimitTaskRatePerMinute, cfg.SMTPMTA.RateLimits.DefaultPolicy.TaskRatePerMinute)
	assert.Equal(t, DefaultSMTPMTARateLimitBurst, cfg.SMTPMTA.RateLimits.DefaultPolicy.Burst)
	assert.Equal(t, DefaultSMTPMTARateLimitMaxConcurrency, cfg.SMTPMTA.RateLimits.DefaultPolicy.MaxConcurrency)
	assert.True(t, cfg.SMTPMTA.RateLimits.AutoReply.Enabled)
	assert.Equal(t, DefaultSMTPMTAAutoReplyTenantRatePerMinute, cfg.SMTPMTA.RateLimits.AutoReply.TenantRatePerMinute)
	assert.Equal(t, DefaultSMTPMTAAutoReplyRecipientCooldownSeconds, cfg.SMTPMTA.RateLimits.AutoReply.RecipientCooldownSeconds)
	assert.EqualValues(t, DefaultSMTPMTAMaxMessageBytes, cfg.SMTPMTA.RateLimits.MaxMessageBytes)
	assert.Equal(t, DefaultSMTPEgressProbeAddr, cfg.SMTPEgress.Probes.Addr)
	assert.True(t, cfg.SMTPEgress.ConsumeSmarthost)
	assert.Equal(t, DefaultS3EgressStreamName, cfg.S3Egress.StreamName)
	assert.Equal(t, DefaultS3EgressProbeAddr, cfg.S3Egress.Probes.Addr)
	assert.Equal(t, DefaultS3EgressSubject, cfg.S3Egress.Subject)
	assert.Equal(t, 60, cfg.S3Egress.RequestTimeoutSeconds)
	assert.EqualValues(t, DefaultS3EgressMaxPayloadBytes, cfg.S3Egress.MaxPayloadBytes)
	assert.Equal(t, DefaultS3PerBucketRate, cfg.S3Egress.PerBucketRatePerSecond)
	assert.Equal(t, DefaultS3PerBucketBurst, cfg.S3Egress.PerBucketBurst)
	assert.Equal(t, DefaultS3PerBucketConcurrency, cfg.S3Egress.PerBucketMaxConcurrency)
	assert.Equal(t, DefaultLedgerWriterStreamName, cfg.LedgerWriter.StreamName)
	assert.Equal(t, DefaultLedgerWriterProbeAddr, cfg.LedgerWriter.Probes.Addr)
	assert.Equal(t, DefaultLedgerWriterSubject, cfg.LedgerWriter.Subject)
	assert.Equal(t, DefaultLedgerWriterSubjectWildcard, cfg.LedgerWriter.SubjectWildcard)
	assert.Equal(t, DefaultLedgerWriterConsumerName, cfg.LedgerWriter.ConsumerName)
	assert.Equal(t, DefaultLedgerWriterBatchSize, cfg.LedgerWriter.BatchSize)
	assert.Equal(t, DefaultLedgerWriterFlushIntervalMS, cfg.LedgerWriter.FlushIntervalMS)
	assert.Equal(t, DefaultLedgerWriterAckWaitSeconds, cfg.LedgerWriter.AckWaitSeconds)
	assert.Equal(t, DefaultLedgerWriterMaxPending, cfg.LedgerWriter.MaxPending)
	assert.Equal(t, DefaultLedgerWriterInsertTimeout, cfg.LedgerWriter.InsertTimeoutSeconds)
	assert.Equal(t, DefaultOutboundScanStreamName, cfg.OutboundScan.StreamName)
	assert.Equal(t, DefaultOutboundScanProbeAddr, cfg.OutboundScan.Probes.Addr)
	assert.Equal(t, DefaultOutboundScanSubject, cfg.OutboundScan.Subject)
	assert.Equal(t, DefaultOutboundScanConsumerName, cfg.OutboundScan.ConsumerName)
	assert.Equal(t, DefaultOutboundScanAckWaitSeconds, cfg.OutboundScan.AckWaitSeconds)
	assert.Equal(t, DefaultOutboundScanMaxPending, cfg.OutboundScan.MaxPending)
	assert.Equal(t, DefaultOutboundScanMaxDeliver, cfg.OutboundScan.MaxDeliver)
	assert.EqualValues(t, DefaultOutboundScanMaxMessageBytes, cfg.OutboundScan.MaxMessageBytes)
	assert.Equal(t, DefaultRawMessageAddr, cfg.RawMessage.Addr)
	assert.Equal(t, DefaultRawMessageReadTimeout, cfg.RawMessage.ReadTimeoutSeconds)
	assert.Equal(t, DefaultRawMessageWriteTimeout, cfg.RawMessage.WriteTimeoutSeconds)
	assert.Equal(t, DefaultRawMessageShutdownTimeout, cfg.RawMessage.ShutdownTimeoutSeconds)
	assert.Equal(t, DefaultRawMessageTokenIssuer, cfg.RawMessage.TokenIssuer)
	assert.Equal(t, DefaultRawMessageTokenAudience, cfg.RawMessage.TokenAudience)
	assert.EqualValues(t, DefaultRawMessageMaxPayloadBytes, cfg.RawMessage.MaxPayloadBytes)
	assert.False(t, cfg.Rspamd.Enabled)
	assert.Equal(t, DefaultRspamdAddr, cfg.Rspamd.Addr)
	assert.Equal(t, DefaultRspamdControllerAddr, cfg.Rspamd.ControllerAddr)
	assert.Equal(t, DefaultRspamdTimeoutSeconds, cfg.Rspamd.TimeoutSeconds)
	assert.Equal(t, DefaultControlPlaneAddr, cfg.ControlPlane.Addr)
	assert.False(t, cfg.ControlPlane.RateLimits.Enabled)
	assert.Equal(t, DefaultControlPlaneRateLimitBackend, cfg.ControlPlane.RateLimits.Backend)
	assert.Equal(t, []string{DefaultControlPlaneRateLimitValkeyAddress}, cfg.ControlPlane.RateLimits.Valkey.Addresses)
	assert.Equal(t, DefaultControlPlaneRateLimitValkeyKeyPrefix, cfg.ControlPlane.RateLimits.Valkey.KeyPrefix)
	assert.Equal(t, DefaultControlPlaneRateLimitValkeyConnect, cfg.ControlPlane.RateLimits.Valkey.ConnectTimeoutSeconds)
	assert.Equal(t, "corbie.mx", cfg.ControlPlane.DNS.PlatformZone)
	assert.Empty(t, cfg.ControlPlane.DNS.AuthorizedSendingSources)
	assert.Equal(t, 300, cfg.ControlPlane.DNS.RecordTTLSeconds)
	assert.False(t, cfg.ControlPlane.Auth.Enabled)
	assert.Equal(t, []string{"RS256"}, cfg.ControlPlane.Auth.AllowedAlgorithms)
	assert.Equal(t, DefaultControlPlaneAuthClockSkew, cfg.ControlPlane.Auth.ClockSkewSeconds)
	assert.Equal(t, DefaultControlPlaneJWKSRefresh, cfg.ControlPlane.Auth.RefreshIntervalSeconds)
	assert.Equal(t, DefaultControlPlaneJWKSFetch, cfg.ControlPlane.Auth.RefreshTimeoutSeconds)
	assert.Equal(t, DefaultZitadelAdminTimeout, cfg.ControlPlane.Zitadel.TimeoutSeconds)
	assert.Equal(t, DefaultSchedulerIdentityScan, cfg.Scheduler.Identity.ScanIntervalSeconds)
	assert.Equal(t, DefaultSchedulerIdentityDrift, cfg.Scheduler.Identity.ReadyDriftIntervalSeconds)
	assert.Equal(t, DefaultSchedulerIdentityJitter, cfg.Scheduler.Identity.ReadyDriftJitterSeconds)
	assert.EqualValues(t, DefaultSchedulerIdentityScanLimit, cfg.Scheduler.Identity.ScanLimit)
	assert.EqualValues(t, DefaultSchedulerIdentityAttempts, cfg.Scheduler.Identity.MaxAttempts)
	assert.Equal(t, DefaultSchedulerIdentityZitadelMS, cfg.Scheduler.Identity.ZitadelMinIntervalMS)
	assert.Equal(t, DefaultSchedulerProbeAddr, cfg.Scheduler.Probes.Addr)
}

func TestLoadRejectsInlineSecrets(t *testing.T) {
	t.Setenv("APP_ENV", "development")

	dir := t.TempDir()
	localFile := filepath.Join(dir, "config.local.yaml")
	err := os.WriteFile(localFile, []byte(
		"db:\n"+
			"  dsn: \"postgres://testuser:testpass@localhost:5432/testdb?sslmode=disable\"\n",
	), 0o600)
	require.NoError(t, err)

	_, err = Load(context.Background(), localFile)

	require.Error(t, err)
	require.ErrorContains(t, err, "inline secrets are not allowed")
	assert.ErrorContains(t, err, "db.dsn")
}

func TestLoadRejectsInlineSMTPSubmissionSourceAbusePassword(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	dir := t.TempDir()
	localFile := filepath.Join(dir, "config.local.yaml")
	err := os.WriteFile(localFile, []byte(
		"smtp_submission:\n"+
			"  source_abuse:\n"+
			"    valkey:\n"+
			"      password: \"not-allowed\"\n",
	), 0o600)
	require.NoError(t, err)

	_, err = Load(context.Background(), localFile)
	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp_submission.source_abuse.valkey.password")
}

func TestResolveSMTPSubmissionSecretsResolvesSourceAbusePassword(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"smtp-submission": map[string]any{
				"valkey": map[string]any{"password": "valkey-password"},
			},
		},
	}}
	resolved, err := ResolveSMTPSubmissionSecrets(context.Background(), provider, "smtp-submission", SMTPSubmission{
		SourceAbuse: SMTPSubmissionSourceAbuse{
			Valkey: SMTPSubmissionSourceAbuseValkey{
				PasswordRef: SecretRef{Path: "services/{service}/valkey", Field: "password"},
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "valkey-password", resolved.SourceAbuse.Valkey.Password)
}

func TestLoadRejectsInlineControlPlaneRateLimitPassword(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	dir := t.TempDir()
	localFile := filepath.Join(dir, "config.local.yaml")
	err := os.WriteFile(localFile, []byte(
		"control_plane:\n"+
			"  rate_limits:\n"+
			"    valkey:\n"+
			"      password: \"not-allowed\"\n",
	), 0o600)
	require.NoError(t, err)

	_, err = Load(context.Background(), localFile)
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.rate_limits.valkey.password")
}

func TestResolveControlPlaneSecretsResolvesRateLimitPassword(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"control-plane": map[string]any{
				"valkey": map[string]any{"password": "valkey-password"},
			},
		},
	}}
	resolved, err := ResolveControlPlaneSecrets(context.Background(), provider, "control-plane", ControlPlane{
		RateLimits: ControlPlaneRateLimits{
			Valkey: ControlPlaneRateLimitValkey{
				PasswordRef: SecretRef{Path: "services/{service}/valkey", Field: "password"},
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "valkey-password", resolved.RateLimits.Valkey.Password)
}

func TestResolveNATSSecretsResolvesUsernameAndPassword(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "config.local.secrets.yaml")
	err := os.WriteFile(secretFile, []byte(
		"services:\n"+
			"  smtp-egress:\n"+
			"    nats:\n"+
			"      url: \"tls://nats.internal:4222\"\n"+
			"      username: \"smtp-egress\"\n"+
			"      password: \"nats-password\"\n",
	), 0o600)
	require.NoError(t, err)
	provider, err := NewLocalSecretProvider(secretFile)
	require.NoError(t, err)

	resolved, err := ResolveNATSSecrets(context.Background(), provider, "smtp-egress", NATS{
		URLRef:      SecretRef{Path: "services/{service}/nats", Field: "url"},
		UsernameRef: SecretRef{Path: "services/{service}/nats", Field: "username"},
		PasswordRef: SecretRef{Path: "services/{service}/nats", Field: "password"},
		InboxPrefix: "_INBOX.mxraven.{service}",
	})
	require.NoError(t, err)
	assert.Equal(t, "tls://nats.internal:4222", resolved.URL)
	assert.Equal(t, "smtp-egress", resolved.Username)
	assert.Equal(t, "nats-password", resolved.Password)
	assert.Equal(t, "_INBOX.mxraven.smtp-egress", resolved.InboxPrefix)
}

func TestResolveNATSTierSecretsIsOptional(t *testing.T) {
	// A deployment without a client tier is valid: the stream owner then leaves the
	// tier's mirror to whoever owns that tier.
	resolved, err := ResolveNATSTierSecrets(context.Background(), &LocalSecretProvider{}, "nats-bootstrap", NATSTier{})
	require.NoError(t, err)
	assert.False(t, resolved.Configured())
	assert.Empty(t, resolved.URL)
}

func TestResolveNATSTierSecretsResolvesTierCredentials(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "config.local.secrets.yaml")
	err := os.WriteFile(secretFile, []byte(
		"services:\n"+
			"  nats-bootstrap:\n"+
			"    nats_client_tier:\n"+
			"      url: \"nats://nats-client-headless:4222\"\n"+
			"      username: \"nats-bootstrap-tier\"\n"+
			"      password: \"tier-password\"\n",
	), 0o600)
	require.NoError(t, err)
	provider, err := NewLocalSecretProvider(secretFile)
	require.NoError(t, err)

	resolved, err := ResolveNATSTierSecrets(context.Background(), provider, "nats-bootstrap", NATSTier{
		URLRef:         SecretRef{Path: "services/{service}/nats_client_tier", Field: "url"},
		UsernameRef:    SecretRef{Path: "services/{service}/nats_client_tier", Field: "username"},
		PasswordRef:    SecretRef{Path: "services/{service}/nats_client_tier", Field: "password"},
		ConnectTimeout: 5,
		OriginDomain:   " mxraven ",
	})
	require.NoError(t, err)
	require.True(t, resolved.Configured())
	assert.Equal(t, "nats://nats-client-headless:4222", resolved.URL)
	assert.Equal(t, "nats-bootstrap-tier", resolved.Username)
	assert.Equal(t, "tier-password", resolved.Password)
	// The origin domain is trimmed, because it is interpolated into a subject.
	assert.Equal(t, "mxraven", resolved.OriginDomain)

	connection := resolved.ConnectionConfig("staging")
	assert.Equal(t, "nats://nats-client-headless:4222", connection.URL)
	assert.Equal(t, "staging", connection.Environment)
	assert.Equal(t, 5*time.Second, connection.Timeout)
	// The tier's in-cluster client port is plaintext; public clients terminate TLS
	// at the ingress in front of the websocket listener.
	assert.Empty(t, connection.TLSCAFile)
	assert.Empty(t, connection.TLSServerName)
}

func TestResolveNATSTierSecretsRequiresBothCredentialRefs(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{"bootstrap": map[string]any{"tier": map[string]any{"url": "nats://tier:4222"}}},
	}}
	_, err := ResolveNATSTierSecrets(context.Background(), provider, "bootstrap", NATSTier{
		URLRef:       SecretRef{Path: "services/bootstrap/tier", Field: "url"},
		UsernameRef:  SecretRef{Path: "services/bootstrap/tier", Field: "username"},
		OriginDomain: "mxraven",
	})
	require.Error(t, err)
}

func TestResolveNATSTierSecretsAllowsAConnectionWithoutAMirrorOrigin(t *testing.T) {
	// A consumer-only client of the tier manages consumers and never follows the
	// mirror, so it has no origin domain; only the mirror owner requires one, and it
	// is rejected at the point the mirror specification is built.
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{"bootstrap": map[string]any{"tier": map[string]any{
			"url": "nats://tier:4222", "username": "u", "password": "p",
		}}},
	}}
	resolved, err := ResolveNATSTierSecrets(context.Background(), provider, "bootstrap", NATSTier{
		URLRef:      SecretRef{Path: "services/bootstrap/tier", Field: "url"},
		UsernameRef: SecretRef{Path: "services/bootstrap/tier", Field: "username"},
		PasswordRef: SecretRef{Path: "services/bootstrap/tier", Field: "password"},
	})
	require.NoError(t, err)
	assert.True(t, resolved.Configured())
	assert.Empty(t, resolved.OriginDomain)
}

func TestResolveNATSSecretsRequiresServiceForInboxTemplate(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{"shared": map[string]any{"nats": map[string]any{"url": "nats://localhost:4222"}}},
	}}
	_, err := ResolveNATSSecrets(context.Background(), provider, "", NATS{
		URLRef:      SecretRef{Path: "services/shared/nats", Field: "url"},
		InboxPrefix: "_INBOX.mxraven.{service}",
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "requires a service name")
}

func TestResolveNATSSecretsRequiresCompleteAuthenticationRefs(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"smtp-egress": map[string]any{
				"nats": map[string]any{"url": "nats://localhost:4222"},
			},
		},
	}}

	_, err := ResolveNATSSecrets(context.Background(), provider, "smtp-egress", NATS{
		URLRef:      SecretRef{Path: "services/{service}/nats", Field: "url"},
		UsernameRef: SecretRef{Path: "services/{service}/nats", Field: "username"},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "must both be set")
}

func TestResolveSMTPEgressSecretsResolvesForwardingKeys(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"forwarding": map[string]any{
				"srs": map[string]any{"active": "0123456789abcdef0123456789abcdef"},
			},
			"smtp-egress": map[string]any{
				"forwarding": map[string]any{"arc_private_key_pem": "private-key", "dsn_private_key_pem": "dsn-private-key"},
			},
		},
	}}
	resolved, err := ResolveSMTPEgressSecrets(context.Background(), provider, "smtp-egress", SMTPEgress{
		Forwarding: SMTPForwarding{
			ARC: SMTPForwardingARC{PrivateKeyRef: SecretRef{Path: "services/{service}/forwarding", Field: "arc_private_key_pem"}},
			DSN: SMTPForwardingDSN{PrivateKeyRef: SecretRef{Path: "services/{service}/forwarding", Field: "dsn_private_key_pem"}},
			SRS: HMACKeyRing{ActiveKID: "active", Keys: []HMACKey{{
				KID: "active", SecretRef: SecretRef{Path: "services/forwarding/srs", Field: "active"},
			}}},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "private-key", resolved.Forwarding.ARC.PrivateKey)
	assert.Equal(t, "dsn-private-key", resolved.Forwarding.DSN.PrivateKey)
	assert.Equal(t, "0123456789abcdef0123456789abcdef", resolved.Forwarding.SRS.Keys[0].Secret)
}

func TestResolveSMTPMTASecretsResolvesSharedSRSKeys(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"forwarding": map[string]any{
				"srs": map[string]any{"active": "0123456789abcdef0123456789abcdef"},
			},
		},
	}}
	resolved, err := ResolveSMTPMTASecrets(context.Background(), provider, "smtp-mta", SMTPMTA{
		Forwarding: SMTPMTAForwarding{
			Domain: "forward.example.test",
			SRS: HMACKeyRing{ActiveKID: "active", Keys: []HMACKey{{
				KID: "active", SecretRef: SecretRef{Path: "services/forwarding/srs", Field: "active"},
			}}},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "0123456789abcdef0123456789abcdef", resolved.Forwarding.SRS.Keys[0].Secret)
}

func TestValidateForwardingConfigurationRejectsDifferentSRSRefs(t *testing.T) {
	mta := SMTPMTAForwarding{
		Domain: "forward.example.test",
		SRS: HMACKeyRing{ActiveKID: "active", Keys: []HMACKey{{
			KID: "active", SecretRef: SecretRef{Path: "services/forwarding/srs", Field: "active"},
		}}},
	}
	egress := SMTPForwarding{
		Domain: "forward.example.test",
		SRS: HMACKeyRing{ActiveKID: "active", Keys: []HMACKey{{
			KID: "active", SecretRef: SecretRef{Path: "services/smtp-egress/srs", Field: "active"},
		}}},
	}

	err := ValidateForwardingConfiguration(mta, egress)
	require.Error(t, err)
	assert.ErrorContains(t, err, "identical key refs")
}

func TestNATSConnectionConfig(t *testing.T) {
	got := (NATS{
		URL:            "tls://nats.internal:4222",
		CredsFile:      "/run/nats/service.creds",
		InboxPrefix:    "_INBOX.mxraven.service-user",
		TLSCAFile:      "/run/nats/ca.crt",
		TLSServerName:  "nats.staging.internal",
		Username:       "service-user",
		Password:       "service-password",
		ConnectTimeout: 12,
	}).ConnectionConfig("staging")

	assert.Equal(t, "tls://nats.internal:4222", got.URL)
	assert.Equal(t, "staging", got.Environment)
	assert.Equal(t, 12*time.Second, got.Timeout)
	assert.Equal(t, "/run/nats/service.creds", got.CredsFile)
	assert.Equal(t, "_INBOX.mxraven.service-user", got.InboxPrefix)
	assert.Equal(t, "/run/nats/ca.crt", got.TLSCAFile)
	assert.Equal(t, "nats.staging.internal", got.TLSServerName)
	assert.Equal(t, "service-user", got.Username)
	assert.Equal(t, "service-password", got.Password)
}

func TestLocalSecretProviderResolvesServicePlaceholder(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "config.local.secrets.yaml")
	err := os.WriteFile(secretFile, []byte(
		"services:\n"+
			"  smtp-egress:\n"+
			"    database:\n"+
			"      dsn: \"postgres://worker:secret@db:5432/app\"\n",
	), 0o600)
	require.NoError(t, err)

	provider, err := NewLocalSecretProvider(secretFile)
	require.NoError(t, err)

	value, err := provider.ReadSecret(context.Background(), SecretRef{
		Path:  "services/{service}/database",
		Field: "dsn",
	}, "smtp-egress")
	require.NoError(t, err)

	assert.Equal(t, "postgres://worker:secret@db:5432/app", value)
}

func TestResolveSMTPSubmission_NormalizesWhitespaceAndDefaults(t *testing.T) {
	resolved, err := ResolveSMTPSubmission(SMTPSubmission{
		Domain: "  submission.example.test  ",
	})
	require.NoError(t, err)

	assert.Equal(t, "submission.example.test", resolved.Domain)
	assert.Equal(t, DefaultSMTPSubmissionAddr, resolved.Addr)
	assert.Equal(t, DefaultSMTPSubmissionTLSSecretPath, resolved.TLS.SecretPath)
	assert.Equal(t, DefaultSMTPTLSRefreshIntervalSeconds, resolved.TLS.RefreshIntervalSeconds)
}

func TestResolveSMTPSubmission_DoesNotRequireLegacyAuth(t *testing.T) {
	resolved, err := ResolveSMTPSubmission(SMTPSubmission{Domain: "submission.example.test"})
	require.NoError(t, err)
	assert.Equal(t, "submission.example.test", resolved.Domain)
}

func TestResolveSMTPSubmissionRejectsNegativeTLSRefreshInterval(t *testing.T) {
	_, err := ResolveSMTPSubmission(SMTPSubmission{
		Domain: "submission.example.test",
		TLS:    SMTPSubmissionTLS{RefreshIntervalSeconds: -1},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp_submission.tls.refresh_interval_seconds")
}

func TestResolveSMTPSubmissionReputationThrottleRejectsInvalidConfig(t *testing.T) {
	_, err := ResolveSMTPSubmission(SMTPSubmission{
		Domain: "submission.example.test",
		ReputationThrottle: SMTPSubmissionReputationThrottle{
			Backend: "redis",
		},
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "smtp_submission.reputation_throttle.backend")

	_, err = ResolveSMTPSubmission(SMTPSubmission{
		Domain: "submission.example.test",
		ReputationThrottle: SMTPSubmissionReputationThrottle{
			ReservationTTLSeconds: -1,
		},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp_submission.reputation_throttle.reservation_ttl_seconds")
}

func TestResolveSMTPSubmissionSourceAbuseNormalizesAndDefaults(t *testing.T) {
	resolved, err := ResolveSMTPSubmissionSourceAbuse(SMTPSubmissionSourceAbuse{
		Backend: "  VALKEY  ",
		Valkey: SMTPSubmissionSourceAbuseValkey{
			Addresses: []string{"  valkey:6379  ", "  "},
			KeyPrefix: "  mxraven:test:  ",
		},
	})
	require.NoError(t, err)

	assert.Equal(t, "valkey", resolved.Backend)
	assert.Equal(t, []string{"valkey:6379"}, resolved.Valkey.Addresses)
	assert.Equal(t, "mxraven:test", resolved.Valkey.KeyPrefix)
	assert.Equal(t, DefaultSMTPSubmissionSourceSessionRate, resolved.SessionRatePerMinute)
	assert.Equal(t, DefaultSMTPSubmissionFailedAuthBurst, resolved.FailedAuthBurst)
	assert.Equal(t, DefaultSMTPSubmissionAuthLockoutSeconds, resolved.AuthLockoutSeconds)
}

func TestResolveSMTPSubmissionSourceAbuseRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name    string
		cfg     SMTPSubmissionSourceAbuse
		wantErr string
	}{
		{name: "backend", cfg: SMTPSubmissionSourceAbuse{Backend: "redis"}, wantErr: "source_abuse.backend"},
		{name: "session rate", cfg: SMTPSubmissionSourceAbuse{SessionRatePerMinute: -1}, wantErr: "session_rate_per_minute"},
		{name: "session burst", cfg: SMTPSubmissionSourceAbuse{SessionBurst: -1}, wantErr: "session_burst"},
		{name: "session concurrency", cfg: SMTPSubmissionSourceAbuse{MaxConcurrentSessions: -1}, wantErr: "max_concurrent_sessions"},
		{name: "failed auth rate", cfg: SMTPSubmissionSourceAbuse{FailedAuthRatePerMinute: -1}, wantErr: "failed_auth_rate_per_minute"},
		{name: "failed auth burst", cfg: SMTPSubmissionSourceAbuse{FailedAuthBurst: -1}, wantErr: "failed_auth_burst"},
		{name: "lockout", cfg: SMTPSubmissionSourceAbuse{AuthLockoutSeconds: -1}, wantErr: "auth_lockout_seconds"},
		{name: "reservation ttl", cfg: SMTPSubmissionSourceAbuse{ReservationTTLSeconds: -1}, wantErr: "reservation_ttl_seconds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ResolveSMTPSubmissionSourceAbuse(tt.cfg)
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestResolveSMTPMTA_NormalizesWhitespaceAndDefaults(t *testing.T) {
	resolved, err := ResolveSMTPMTA(SMTPMTA{
		Domain:     "  mx.example.test  ",
		Forwarding: validSMTPMTAForwarding(),
		RateLimits: SMTPMTARateLimits{
			Backend: "  VALKEY  ",
			Valkey: SMTPMTARateLimitValkey{
				Addresses: []string{"  valkey:6379  ", "  "},
				KeyPrefix: "  mxraven:test:  ",
			},
		},
	})
	require.NoError(t, err)

	assert.Equal(t, "mx.example.test", resolved.Domain)
	assert.Equal(t, DefaultSMTPMTAAddr, resolved.Addr)
	assert.Equal(t, DefaultSMTPMTATLSSecretPath, resolved.TLS.SecretPath)
	assert.Equal(t, DefaultSMTPTLSRefreshIntervalSeconds, resolved.TLS.RefreshIntervalSeconds)
	assert.Equal(t, "valkey", resolved.RateLimits.Backend)
	assert.Equal(t, []string{"valkey:6379"}, resolved.RateLimits.Valkey.Addresses)
	assert.Equal(t, "mxraven:test", resolved.RateLimits.Valkey.KeyPrefix)
	assert.Equal(t, DefaultSMTPMTARateLimitBurst, resolved.RateLimits.DefaultPolicy.Burst)
}

func TestResolveSMTPMTARejectsNegativeTLSRefreshInterval(t *testing.T) {
	_, err := ResolveSMTPMTA(SMTPMTA{
		Domain:     "mx.example.test",
		TLS:        SMTPMTATLS{RefreshIntervalSeconds: -1},
		Forwarding: validSMTPMTAForwarding(),
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp_mta.tls.refresh_interval_seconds")
}

func TestResolveSMTPMTARejectsInvalidRateLimit(t *testing.T) {
	_, err := ResolveSMTPMTA(SMTPMTA{
		Domain:     "mx.example.test",
		Forwarding: validSMTPMTAForwarding(),
		RateLimits: SMTPMTARateLimits{
			DefaultPolicy: SMTPMTARateLimitPolicy{MessageRatePerMinute: -1},
		},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp_mta.rate_limits.default_policy.message_rate_per_minute")
}

func validSMTPMTAForwarding() SMTPMTAForwarding {
	return SMTPMTAForwarding{
		Domain: "forward.example.test",
		SRS: HMACKeyRing{
			ActiveKID: "k1",
			Keys:      []HMACKey{{KID: "k1", Secret: "0123456789abcdef0123456789abcdef"}},
		},
	}
}

func TestResolveMessageSpool_NormalizesWhitespace(t *testing.T) {
	resolved, err := ResolveMessageSpool(MessageSpool{
		RootPath:     "  ./temp/shared-spool  ",
		WorkRootPath: "  ./temp/work-spool  ",
	})
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean("./temp/shared-spool"), resolved.RootPath)
	assert.Equal(t, filepath.Clean("./temp/work-spool"), resolved.WorkRootPath)
}

func TestResolveMessageSpool_RequiresRootPath(t *testing.T) {
	_, err := ResolveMessageSpool(MessageSpool{})
	require.Error(t, err)
	assert.ErrorContains(t, err, "message_spool.root_path")
}

func TestResolveMessageSpool_DefaultsWorkRootToSiblingWorkRoot(t *testing.T) {
	resolved, err := ResolveMessageSpool(MessageSpool{RootPath: " ./temp/shared-spool "})
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean("./temp/shared-spool"), resolved.RootPath)
	assert.Equal(t, filepath.Clean("./temp/shared-work"), resolved.WorkRootPath)
}

func TestResolveMessageSpool_RejectsWorkRootMatchingRoot(t *testing.T) {
	_, err := ResolveMessageSpool(MessageSpool{
		RootPath:     "./temp/shared-spool",
		WorkRootPath: "./temp/shared-spool",
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "message_spool.work_root_path")
}

func TestResolveSMTPEgressAcceptsAdaptiveDestinationThrottle(t *testing.T) {
	resolved, err := ResolveSMTPEgress(validSMTPEgressConfig())
	require.NoError(t, err)

	assert.True(t, resolved.DestinationDefault.Adaptive.Enabled)
	assert.Equal(t, DefaultSMTPEgressAdaptiveWindow, resolved.DestinationDefault.Adaptive.WindowSeconds)
	assert.Equal(t, DefaultSMTPEgressAdaptiveMinSamples, resolved.DestinationDefault.Adaptive.MinSamples)
	assert.Equal(t, DefaultSMTPEgressAdaptiveMinRate, resolved.DestinationDefault.Adaptive.MinRateMultiplier)
	assert.Equal(t, DefaultSMTPEgressAdaptiveRecovery, resolved.DestinationDefault.Adaptive.RecoverySeconds)
}

func TestResolveSMTPEgressRejectsInvalidAdaptiveDestinationThrottle(t *testing.T) {
	cfg := validSMTPEgressConfig()
	cfg.DestinationDefault.Adaptive.MinRateMultiplier = 1.1

	_, err := ResolveSMTPEgress(cfg)

	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp_egress.destination_default.adaptive.min_rate_multiplier")
}

func TestResolveSMTPEgressNormalizesSourceBindings(t *testing.T) {
	cfg := validSMTPEgressConfig()
	cfg.OwnedPools = []SMTPEgressPool{{
		PoolID: " pool-1 ",
		SourceBindings: []SMTPEgressSourceBinding{{
			PublicAddress: " 203.0.113.10 ",
			BindAddress:   " 10.20.0.14 ",
		}},
	}}

	resolved, err := ResolveSMTPEgress(cfg)

	require.NoError(t, err)
	assert.Equal(t, "pool-1", resolved.OwnedPools[0].PoolID)
	assert.Equal(t, "203.0.113.10", resolved.OwnedPools[0].SourceBindings[0].PublicAddress)
	assert.Equal(t, "10.20.0.14", resolved.OwnedPools[0].SourceBindings[0].BindAddress)
}

func TestResolveSMTPEgressRejectsInvalidSourceBindings(t *testing.T) {
	tests := []struct {
		name     string
		bindings []SMTPEgressSourceBinding
		contains string
	}{
		{
			name:     "invalid public address",
			bindings: []SMTPEgressSourceBinding{{PublicAddress: "not-an-ip", BindAddress: "10.0.0.1"}},
			contains: "public_address must be a specific IP address",
		},
		{
			name:     "unspecified bind address",
			bindings: []SMTPEgressSourceBinding{{PublicAddress: "203.0.113.10", BindAddress: "0.0.0.0"}},
			contains: "bind_address must be a specific IP address",
		},
		{
			name:     "different families",
			bindings: []SMTPEgressSourceBinding{{PublicAddress: "203.0.113.10", BindAddress: "2001:db8::10"}},
			contains: "addresses must use the same IP family",
		},
		{
			name: "duplicate public address",
			bindings: []SMTPEgressSourceBinding{
				{PublicAddress: "203.0.113.10", BindAddress: "10.0.0.1"},
				{PublicAddress: "203.0.113.10", BindAddress: "10.0.0.2"},
			},
			contains: "public_address 203.0.113.10 is duplicated",
		},
		{
			name: "duplicate bind address",
			bindings: []SMTPEgressSourceBinding{
				{PublicAddress: "203.0.113.10", BindAddress: "10.0.0.1"},
				{PublicAddress: "203.0.113.11", BindAddress: "10.0.0.1"},
			},
			contains: "bind_address 10.0.0.1 is duplicated",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validSMTPEgressConfig()
			cfg.OwnedPools = []SMTPEgressPool{{PoolID: "pool-1", SourceBindings: tt.bindings}}

			_, err := ResolveSMTPEgress(cfg)

			require.Error(t, err)
			assert.ErrorContains(t, err, tt.contains)
		})
	}
}

func TestResolveS3EgressNormalizesAndDefaults(t *testing.T) {
	cfg := validS3EgressConfig()
	cfg.NodeID = "  s3-node  "
	cfg.StreamName = ""
	cfg.Subject = ""

	resolved, err := ResolveS3Egress(cfg)
	require.NoError(t, err)

	assert.Equal(t, "s3-node", resolved.NodeID)
	assert.Equal(t, DefaultS3EgressStreamName, resolved.StreamName)
	assert.Equal(t, DefaultS3EgressSubject, resolved.Subject)
	assert.Equal(t, DefaultS3PerBucketRate, resolved.PerBucketRatePerSecond)
	assert.Equal(t, DefaultS3PerBucketBurst, resolved.PerBucketBurst)
	assert.Equal(t, DefaultS3PerBucketConcurrency, resolved.PerBucketMaxConcurrency)
}

func TestResolveS3EgressRejectsInvalidRetry(t *testing.T) {
	cfg := validS3EgressConfig()
	cfg.Retry.Attempt1MaxSeconds = 0

	_, err := ResolveS3Egress(cfg)

	require.Error(t, err)
	assert.ErrorContains(t, err, "s3_egress.retry.attempt_1")
}

func TestResolveS3EgressRejectsInvalidPerBucketLimiter(t *testing.T) {
	cfg := validS3EgressConfig()
	cfg.PerBucketMaxConcurrency = 0

	_, err := ResolveS3Egress(cfg)

	require.Error(t, err)
	assert.ErrorContains(t, err, "s3_egress.per_bucket_max_concurrency")
}

func TestResolveLedgerWriterNormalizesAndDefaults(t *testing.T) {
	cfg := validLedgerWriterConfig()
	cfg.NodeID = "  ledger-1  "
	cfg.StreamName = ""
	cfg.Subject = ""
	cfg.SubjectWildcard = ""
	cfg.ConsumerName = ""

	resolved, err := ResolveLedgerWriter(cfg)
	require.NoError(t, err)

	assert.Equal(t, "ledger-1", resolved.NodeID)
	assert.Equal(t, DefaultLedgerWriterStreamName, resolved.StreamName)
	assert.Equal(t, DefaultLedgerWriterSubject, resolved.Subject)
	assert.Equal(t, DefaultLedgerWriterSubjectWildcard, resolved.SubjectWildcard)
	assert.Equal(t, DefaultLedgerWriterConsumerName, resolved.ConsumerName)
}

func TestResolveLedgerWriterRejectsInvalidBatchSettings(t *testing.T) {
	cfg := validLedgerWriterConfig()
	cfg.BatchSize = 0

	_, err := ResolveLedgerWriter(cfg)

	require.Error(t, err)
	assert.ErrorContains(t, err, "ledger_writer.batch_size")
}

func TestResolveOutboundScanNormalizesAndDefaults(t *testing.T) {
	cfg := validOutboundScanConfig()
	cfg.NodeID = "  scanner-1  "
	cfg.StreamName = ""
	cfg.Subject = ""
	cfg.ConsumerName = ""

	resolved, err := ResolveOutboundScan(cfg)
	require.NoError(t, err)

	assert.Equal(t, "scanner-1", resolved.NodeID)
	assert.Equal(t, DefaultOutboundScanStreamName, resolved.StreamName)
	assert.Equal(t, DefaultOutboundScanSubject, resolved.Subject)
	assert.Equal(t, DefaultOutboundScanConsumerName, resolved.ConsumerName)
	assert.Equal(t, DefaultOutboundScanProbeAddr, resolved.Probes.Addr)
}

func TestResolveOutboundScanRejectsInvalidThresholds(t *testing.T) {
	cfg := validOutboundScanConfig()
	cfg.SpamRateHighThreshold = 0.8
	cfg.SpamRateCriticalThreshold = 0.5

	_, err := ResolveOutboundScan(cfg)

	require.Error(t, err)
	assert.ErrorContains(t, err, "spam_rate_critical_threshold")
}

func TestResolveClickHouseDefaultsDatabase(t *testing.T) {
	resolved, err := ResolveClickHouse(ClickHouse{Database: " "})

	require.NoError(t, err)
	assert.Equal(t, DefaultClickHouseDatabase, resolved.Database)
}

func TestResolveClickHouseNormalizesTLSCAFile(t *testing.T) {
	resolved, err := ResolveClickHouse(ClickHouse{
		DSN:       "clickhouse://user:pass@clickhouse.mxraven-production.svc.cluster.local:9440?secure=true",
		TLSCAFile: "  /etc/clickhouse/ca.crt  ",
	})

	require.NoError(t, err)
	assert.Equal(t, "/etc/clickhouse/ca.crt", resolved.TLSCAFile)

	unset, err := ResolveClickHouse(ClickHouse{})
	require.NoError(t, err)
	assert.Empty(t, unset.TLSCAFile)
}

func TestResolveValkeyNormalizesTLSFields(t *testing.T) {
	sourceAbuse, err := ResolveSMTPSubmissionSourceAbuse(SMTPSubmissionSourceAbuse{
		Backend: "valkey",
		Valkey: SMTPSubmissionSourceAbuseValkey{
			TLSCAFile:     "  /etc/valkey/ca.crt  ",
			TLSServerName: "  valkey.mxraven-production.svc.cluster.local  ",
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "/etc/valkey/ca.crt", sourceAbuse.Valkey.TLSCAFile)
	assert.Equal(t, "valkey.mxraven-production.svc.cluster.local", sourceAbuse.Valkey.TLSServerName)

	mta, err := ResolveSMTPMTARateLimits(SMTPMTARateLimits{
		Backend: "valkey",
		Valkey: SMTPMTARateLimitValkey{
			TLSCAFile: "  /etc/valkey/ca.crt  ",
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "/etc/valkey/ca.crt", mta.Valkey.TLSCAFile)

	controlPlane, err := ResolveControlPlaneRateLimits(ControlPlaneRateLimits{
		Enabled: true,
		Valkey: ControlPlaneRateLimitValkey{
			TLSCAFile: "  /etc/valkey/ca.crt  ",
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "/etc/valkey/ca.crt", controlPlane.Valkey.TLSCAFile)

	// An unset CA keeps the plaintext development and staging listeners working.
	unset, err := ResolveSMTPMTARateLimits(SMTPMTARateLimits{Backend: "valkey"})
	require.NoError(t, err)
	assert.Empty(t, unset.Valkey.TLSCAFile)
	assert.Empty(t, unset.Valkey.TLSServerName)
}

func TestResolveRawMessageHTTPNormalizesAndDefaults(t *testing.T) {
	cfg := validRawMessageHTTPConfig()
	cfg.Addr = "  :18083  "
	cfg.ReadTimeoutSeconds = 0
	cfg.WriteTimeoutSeconds = 0
	cfg.ShutdownTimeoutSeconds = 0
	cfg.TokenIssuer = ""
	cfg.TokenAudience = ""
	cfg.MaxPayloadBytes = 0

	resolved, err := ResolveRawMessageHTTP(cfg)
	require.NoError(t, err)

	assert.Equal(t, ":18083", resolved.Addr)
	assert.Equal(t, DefaultRawMessageReadTimeout, resolved.ReadTimeoutSeconds)
	assert.Equal(t, DefaultRawMessageWriteTimeout, resolved.WriteTimeoutSeconds)
	assert.Equal(t, DefaultRawMessageShutdownTimeout, resolved.ShutdownTimeoutSeconds)
	assert.Equal(t, DefaultRawMessageTokenIssuer, resolved.TokenIssuer)
	assert.Equal(t, DefaultRawMessageTokenAudience, resolved.TokenAudience)
	assert.EqualValues(t, DefaultRawMessageMaxPayloadBytes, resolved.MaxPayloadBytes)
}

func TestResolveRawMessageHTTPRejectsMissingSigningKey(t *testing.T) {
	cfg := validRawMessageHTTPConfig()
	cfg.Signing.ActiveKID = "missing"

	_, err := ResolveRawMessageHTTP(cfg)

	require.Error(t, err)
	assert.ErrorContains(t, err, "raw_message.signing.active_kid")
}

func TestResolveRawMessageHTTPRejectsProductionPlaceholderSecret(t *testing.T) {
	cfg := validRawMessageHTTPConfig()
	cfg.Signing.Keys[0].Secret = "local-dev-raw-message-signing-secret-change-me"

	_, err := ResolveRawMessageHTTPForEnv("production", cfg)

	require.Error(t, err)
	assert.ErrorContains(t, err, "development placeholder")
}

func TestResolveEtcd_NormalizesAndDefaults(t *testing.T) {
	resolved, err := ResolveEtcd(Etcd{
		Endpoints:     []string{"  http://localhost:2379  ", ""},
		Username:      "  dev  ",
		Password:      "  secret  ",
		DNSPathPrefix: "skydns/",
	})
	require.NoError(t, err)

	assert.Equal(t, []string{"http://localhost:2379"}, resolved.Endpoints)
	assert.Equal(t, "dev", resolved.Username)
	assert.Equal(t, "secret", resolved.Password)
	assert.Equal(t, 5, resolved.DialTimeoutSeconds)
	assert.Equal(t, "/skydns", resolved.DNSPathPrefix)
	assert.Empty(t, resolved.TLSCAFile)
}

func TestResolveEtcd_NormalizesTLSFiles(t *testing.T) {
	resolved, err := ResolveEtcd(Etcd{
		Endpoints:   []string{"https://etcd.mxraven-production.svc.cluster.local:2379"},
		TLSCAFile:   "  /etc/etcd/ca.crt  ",
		TLSCertFile: "  /etc/etcd/tls.crt  ",
		TLSKeyFile:  "  /etc/etcd/tls.key  ",
	})
	require.NoError(t, err)
	assert.Equal(t, "/etc/etcd/ca.crt", resolved.TLSCAFile)
	assert.Equal(t, "/etc/etcd/tls.crt", resolved.TLSCertFile)
	assert.Equal(t, "/etc/etcd/tls.key", resolved.TLSKeyFile)

	// A CA alone is valid: server authentication without a client certificate.
	caOnly, err := ResolveEtcd(Etcd{
		Endpoints: []string{"https://etcd.mxraven-production.svc.cluster.local:2379"},
		TLSCAFile: "/etc/etcd/ca.crt",
	})
	require.NoError(t, err)
	assert.Empty(t, caOnly.TLSCertFile)
}

func TestResolveEtcd_RequiresBothCertAndKey(t *testing.T) {
	_, err := ResolveEtcd(Etcd{
		Endpoints:   []string{"https://etcd.mxraven-production.svc.cluster.local:2379"},
		TLSCertFile: "/etc/etcd/tls.crt",
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "etcd.tls_cert_file and etcd.tls_key_file must both be set")
}

func TestResolveEtcd_RequiresEndpoints(t *testing.T) {
	_, err := ResolveEtcd(Etcd{})
	require.Error(t, err)
	assert.ErrorContains(t, err, "etcd.endpoints")
}

func TestResolveRspamd_NormalizesWhitespaceAndDefaults(t *testing.T) {
	resolved, err := ResolveRspamd(Rspamd{
		Enabled:        true,
		Addr:           "  http://localhost:21332  ",
		ControllerAddr: "  http://localhost:21334  ",
	})
	require.NoError(t, err)

	assert.True(t, resolved.Enabled)
	assert.Equal(t, "http://localhost:21332", resolved.Addr)
	assert.Equal(t, "http://localhost:21334", resolved.ControllerAddr)
	assert.Equal(t, DefaultRspamdTimeoutSeconds, resolved.TimeoutSeconds)
}

func TestResolveControlPlane_NormalizesAuthAndZitadelConfig(t *testing.T) {
	resolved, err := ResolveControlPlane("development", ControlPlane{
		Addr: "  :18080  ",
		DNS: ControlPlaneDNS{
			PlatformZone:             "  dns.example.test  ",
			InboundSMTPHostname:      "  SMTP.example.test.  ",
			AuthorizedSendingSources: []string{" 192.0.2.10 "},
			RecordTTLSeconds:         600,
		},
		Auth: ControlPlaneAuth{
			Enabled:                true,
			Issuer:                 "  https://id.example.test/realms/mxraven  ",
			Audiences:              []string{" control-plane ", "", "control-plane", " mxraven-ui "},
			InteractiveClientIDs:   []string{" mxraven-ui ", "", "mxraven-ui", " admin-console "},
			AllowedAlgorithms:      []string{" RS256 ", "", "PS256", "RS256"},
			ClockSkewSeconds:       45,
			RefreshIntervalSeconds: 120,
			RefreshTimeoutSeconds:  15,
		},
		Zitadel: ControlPlaneZitadel{
			BaseURL:          "  https://id.example.test  ",
			AdminPAT:         "  super-secret  ",
			MxRavenProjectID: "  project-123  ",
			TenantRoleKeys:   []string{" tenant.read ", "", "tenant.read", "tenant.write"},
			TimeoutSeconds:   25,
		},
	})
	require.NoError(t, err)

	assert.Equal(t, ":18080", resolved.Addr)
	assert.Equal(t, "dns.example.test", resolved.DNS.PlatformZone)
	assert.Equal(t, "smtp.example.test", resolved.DNS.InboundSMTPHostname)
	assert.Equal(t, []string{"192.0.2.10"}, resolved.DNS.AuthorizedSendingSources)
	assert.Equal(t, 600, resolved.DNS.RecordTTLSeconds)
	assert.Equal(t, "https://id.example.test/realms/mxraven", resolved.Auth.Issuer)
	assert.Equal(t, "https://id.example.test/realms/mxraven/oauth/v2/keys", resolved.Auth.JWKSURL)
	assert.Equal(t, "https://id.example.test/realms/mxraven/oauth/v2/introspect", resolved.Auth.IntrospectionURL)
	assert.Equal(t, []string{"control-plane", "mxraven-ui"}, resolved.Auth.Audiences)
	assert.Equal(t, []string{"mxraven-ui", "admin-console"}, resolved.Auth.InteractiveClientIDs)
	assert.Equal(t, []string{"RS256", "PS256"}, resolved.Auth.AllowedAlgorithms)
	assert.Equal(t, 45, resolved.Auth.ClockSkewSeconds)
	assert.Equal(t, 120, resolved.Auth.RefreshIntervalSeconds)
	assert.Equal(t, 15, resolved.Auth.RefreshTimeoutSeconds)
	assert.Equal(t, "https://id.example.test", resolved.Zitadel.BaseURL)
	assert.Equal(t, "super-secret", resolved.Zitadel.AdminPAT)
	assert.Equal(t, "project-123", resolved.Zitadel.MxRavenProjectID)
	assert.Equal(t, []string{"tenant.read", "tenant.write"}, resolved.Zitadel.TenantRoleKeys)
	assert.Equal(t, 25, resolved.Zitadel.TimeoutSeconds)
}

func TestResolveControlPlaneRateLimits_NormalizesValkeyConfig(t *testing.T) {
	resolved, err := ResolveControlPlaneRateLimits(ControlPlaneRateLimits{
		Enabled: true,
		Backend: " VALKEY ",
		Valkey: ControlPlaneRateLimitValkey{
			Addresses:             []string{" valkey-a:6379 ", "", "valkey-a:6379", " valkey-b:6379"},
			Username:              " limiter ",
			KeyPrefix:             " :mxraven:test:control-plane: ",
			ConnectTimeoutSeconds: 7,
		},
	})
	require.NoError(t, err)

	assert.True(t, resolved.Enabled)
	assert.Equal(t, "valkey", resolved.Backend)
	assert.Equal(t, []string{"valkey-a:6379", "valkey-b:6379"}, resolved.Valkey.Addresses)
	assert.Equal(t, "limiter", resolved.Valkey.Username)
	assert.Equal(t, "mxraven:test:control-plane", resolved.Valkey.KeyPrefix)
	assert.Equal(t, 7, resolved.Valkey.ConnectTimeoutSeconds)
}

func TestResolveControlPlaneRateLimits_RequiresValkey(t *testing.T) {
	_, err := ResolveControlPlaneRateLimits(ControlPlaneRateLimits{Backend: "memory"})
	require.Error(t, err)
	assert.ErrorContains(t, err, "must be valkey")
}

func TestResolveControlPlaneRequiresInboundSMTPHostname(t *testing.T) {
	_, err := ResolveControlPlane("development", ControlPlane{})
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.dns.inbound_smtp_hostname")
}

func TestResolveControlPlane_RequiresIssuerWhenAuthEnabled(t *testing.T) {
	_, err := ResolveControlPlane("development", ControlPlane{
		DNS: ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		Auth: ControlPlaneAuth{
			Enabled:   true,
			Audiences: []string{"control-plane"},
		},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.auth.issuer")
}

func TestResolveControlPlane_RequiresInteractiveClientIDsWhenAuthEnabled(t *testing.T) {
	_, err := ResolveControlPlane("development", ControlPlane{
		DNS: ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		Auth: ControlPlaneAuth{
			Enabled:   true,
			Issuer:    "https://id.example.test",
			Audiences: []string{"control-plane"},
		},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.auth.interactive_client_ids")
}

func TestResolveControlPlane_RequiresAuthEnabledInProduction(t *testing.T) {
	_, err := ResolveControlPlane("production", ControlPlane{
		DNS: ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.auth.enabled must be true when APP_ENV=production")
}

func TestResolveControlPlane_AllowsAuthDisabledOutsideProduction(t *testing.T) {
	resolved, err := ResolveControlPlane("development", ControlPlane{
		DNS: ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
	})
	require.NoError(t, err)
	assert.False(t, resolved.Auth.Enabled)
}

func platformMailFixture() ControlPlanePlatformMail {
	return ControlPlanePlatformMail{
		Enabled:             true,
		FromAddress:         "mxRaven <notify@example.test>",
		ReplyToAddress:      "support@example.test",
		SupportAddress:      "support@example.test",
		DashboardBaseURL:    "http://dashboard.example.test/",
		SiteBaseURL:         "http://site.example.test/",
		ConfirmationBaseURL: " http://dashboard.example.test/verify-forwarding-destination/ ",
		SMTP: ControlPlanePlatformMailSMTP{
			Host: " smtp.example.test ", EHLOHostname: " control.example.test ",
			UsernameRef: SecretRef{Path: "services/{service}/platform-mail-smtp", Field: "username"},
			PasswordRef: SecretRef{Path: "services/{service}/platform-mail-smtp", Field: "password"},
		},
	}
}

// TestResolveControlPlane_PlatformMailNeedsNoResolvedSecret covers the services that
// load the shared control-plane block but never send platform mail. They cannot read
// the submission secret and must not be required to hold one, so validation accepts
// the refs alone; the control plane turns a missing secret into a fatal transport
// error instead.
func TestResolveControlPlane_PlatformMailNeedsNoResolvedSecret(t *testing.T) {
	resolved, err := ResolveControlPlane("staging", ControlPlane{
		DNS:          ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		PlatformMail: platformMailFixture(),
	})
	require.NoError(t, err)
	assert.Empty(t, resolved.PlatformMail.SMTP.Username)
	assert.Empty(t, resolved.PlatformMail.SMTP.Password)
	assert.Equal(t, "services/{service}/platform-mail-smtp", resolved.PlatformMail.SMTP.UsernameRef.Path)
}

func TestResolveControlPlane_ValidatesPlatformMail(t *testing.T) {
	resolved, err := ResolveControlPlane("development", ControlPlane{
		DNS:          ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		PlatformMail: platformMailFixture(),
	})
	require.NoError(t, err)
	mail := resolved.PlatformMail
	assert.Equal(t, "mxRaven <notify@example.test>", mail.FromAddress)
	assert.Equal(t, "support@example.test", mail.ReplyToAddress)
	assert.Equal(t, "http://dashboard.example.test", mail.DashboardBaseURL)
	assert.Equal(t, "http://site.example.test", mail.SiteBaseURL)
	assert.Equal(t, "http://dashboard.example.test/verify-forwarding-destination", mail.ConfirmationBaseURL)
	assert.Equal(t, "smtp.example.test", mail.SMTP.Host)
	assert.Equal(t, "control.example.test", mail.SMTP.EHLOHostname)
	assert.Equal(t, 587, mail.SMTP.Port)
	assert.Equal(t, "starttls_required", mail.SMTP.TLSMode)
	assert.Equal(t, 10, mail.SMTP.ConnectTimeoutSeconds)
	assert.Equal(t, 30, mail.SMTP.ReadTimeoutSeconds)
	assert.Equal(t, 30, mail.SMTP.WriteTimeoutSeconds)
}

func TestResolveControlPlane_RejectsIncompletePlatformMail(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		mutate  func(*ControlPlanePlatformMail)
		wantErr string
	}{
		{"missing reply-to", func(c *ControlPlanePlatformMail) { c.ReplyToAddress = "" }, "reply_to_address"},
		{"missing support", func(c *ControlPlanePlatformMail) { c.SupportAddress = "" }, "support_address"},
		{"missing from", func(c *ControlPlanePlatformMail) { c.FromAddress = "" }, "from_address"},
		{"missing dashboard", func(c *ControlPlanePlatformMail) { c.DashboardBaseURL = "" }, "dashboard_base_url"},
		{"missing site", func(c *ControlPlanePlatformMail) { c.SiteBaseURL = "" }, "site_base_url"},
		{"missing confirmation", func(c *ControlPlanePlatformMail) { c.ConfirmationBaseURL = "" }, "confirmation_base_url"},
		{"missing smtp host", func(c *ControlPlanePlatformMail) { c.SMTP.Host = "" }, "smtp.host"},
		{"missing ehlo", func(c *ControlPlanePlatformMail) { c.SMTP.EHLOHostname = "" }, "smtp.ehlo_hostname"},
		{"missing username ref", func(c *ControlPlanePlatformMail) { c.SMTP.UsernameRef = SecretRef{} }, "username_ref"},
		{"missing password ref", func(c *ControlPlanePlatformMail) { c.SMTP.PasswordRef = SecretRef{} }, "password_ref"},
		{"bad tls mode", func(c *ControlPlanePlatformMail) { c.SMTP.TLSMode = "plaintext" }, "tls_mode"},
		{"confirmation fragment", func(c *ControlPlanePlatformMail) { c.ConfirmationBaseURL = "https://app.example.test/verify#existing" }, "must not contain"},
		{"dashboard query", func(c *ControlPlanePlatformMail) { c.DashboardBaseURL = "https://app.example.test/?a=1" }, "must not contain"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			mail := platformMailFixture()
			testCase.mutate(&mail)
			_, err := ResolveControlPlane("development", ControlPlane{
				DNS:          ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
				PlatformMail: mail,
			})
			require.Error(t, err)
			assert.ErrorContains(t, err, testCase.wantErr)
		})
	}
}

func TestResolveControlPlane_PlatformMailRequiresHTTPSInProduction(t *testing.T) {
	// The resolver is exercised directly: production control-plane settings carry
	// unrelated auth requirements that would mask the URL check under test.
	mail := platformMailFixture()
	mail.ConfirmationBaseURL = "https://app.example.test/verify-forwarding-destination"
	_, err := ResolveControlPlanePlatformMail("production", mail, ControlPlaneLegacyForwardingVerification{})
	require.Error(t, err)
	assert.ErrorContains(t, err, "must use https in production")
}

func TestResolveControlPlane_RejectsRetiredForwardingVerificationSection(t *testing.T) {
	_, err := ResolveControlPlane("development", ControlPlane{
		DNS: ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		ForwardingVerification: ControlPlaneLegacyForwardingVerification{
			Enabled:             true,
			ConfirmationBaseURL: "https://app.example.test/verify-forwarding-destination",
		},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.forwarding_verification was renamed to control_plane.platform_mail")
}

func TestResolveControlPlane_PlatformMailDisabledSkipsValidation(t *testing.T) {
	resolved, err := ResolveControlPlanePlatformMail("production", ControlPlanePlatformMail{}, ControlPlaneLegacyForwardingVerification{})
	require.NoError(t, err)
	assert.False(t, resolved.Enabled)
	assert.Equal(t, 587, resolved.SMTP.Port)
	assert.Equal(t, "starttls_required", resolved.SMTP.TLSMode)
}

func TestResolveControlPlane_RequiresCompleteZitadelConfig(t *testing.T) {
	_, err := ResolveControlPlane("development", ControlPlane{
		DNS: ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		Zitadel: ControlPlaneZitadel{
			BaseURL:          "https://id.example.test",
			MxRavenProjectID: "project-123",
		},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.zitadel requires")
}

func TestResolveControlPlane_RegistrationDefaultsWhenDisabled(t *testing.T) {
	resolved, err := ResolveControlPlane("development", ControlPlane{
		DNS: ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
	})
	require.NoError(t, err)
	assert.False(t, resolved.Registration.Enabled)
	assert.Equal(t, DefaultControlPlaneTurnstileVerifyURL, resolved.Registration.TurnstileVerifyURL)
	assert.Equal(t, DefaultControlPlaneTurnstileTimeout, resolved.Registration.TurnstileTimeoutSeconds)
	assert.Equal(t, float64(DefaultControlPlaneRegistrationPerMinute), resolved.Registration.RequestsPerMinute)
	assert.Equal(t, DefaultControlPlaneRegistrationBurst, resolved.Registration.Burst)
}

func TestResolveControlPlane_RegistrationNormalizesConfig(t *testing.T) {
	resolved, err := ResolveControlPlane("development", ControlPlane{
		DNS: ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		Zitadel: ControlPlaneZitadel{
			BaseURL: "https://id.example.test", AdminPAT: "pat",
			MxRavenProjectID: "project-123", TenantRoleKeys: []string{"tenant.read"},
		},
		Registration: ControlPlaneRegistration{
			Enabled:               true,
			AccountOrganizationID: "  123456789  ",
			TurnstileSecretRef:    SecretRef{Path: "services/{service}/turnstile", Field: "secret_key"},
			TurnstileVerifyURL:    " https://turnstile.example.test/siteverify/ ",
		},
	})
	require.NoError(t, err)
	assert.True(t, resolved.Registration.Enabled)
	assert.Equal(t, "123456789", resolved.Registration.AccountOrganizationID)
	assert.Equal(t, "https://turnstile.example.test/siteverify", resolved.Registration.TurnstileVerifyURL)
}

func TestResolveControlPlane_RegistrationEnabledRequiresZitadel(t *testing.T) {
	_, err := ResolveControlPlane("development", ControlPlane{
		DNS:          ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		Registration: ControlPlaneRegistration{Enabled: true, AccountOrganizationID: "123"},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.registration.enabled requires control_plane.zitadel")
}

func TestResolveControlPlane_RegistrationEnabledRequiresAccountOrganizationID(t *testing.T) {
	_, err := ResolveControlPlane("development", ControlPlane{
		DNS: ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		Zitadel: ControlPlaneZitadel{
			BaseURL: "https://id.example.test", AdminPAT: "pat",
			MxRavenProjectID: "project-123", TenantRoleKeys: []string{"tenant.read"},
		},
		Registration: ControlPlaneRegistration{Enabled: true},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.registration.account_organization_id")
}

func TestResolveControlPlane_RegistrationEnabledRequiresTurnstileSecretRef(t *testing.T) {
	_, err := ResolveControlPlane("development", ControlPlane{
		DNS: ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		Zitadel: ControlPlaneZitadel{
			BaseURL: "https://id.example.test", AdminPAT: "pat",
			MxRavenProjectID: "project-123", TenantRoleKeys: []string{"tenant.read"},
		},
		Registration: ControlPlaneRegistration{Enabled: true, AccountOrganizationID: "123"},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.registration.turnstile_secret_ref")
}

func TestResolveControlPlane_RegistrationRejectsInvalidTurnstileURL(t *testing.T) {
	_, err := ResolveControlPlane("development", ControlPlane{
		DNS: ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		Zitadel: ControlPlaneZitadel{
			BaseURL: "https://id.example.test", AdminPAT: "pat",
			MxRavenProjectID: "project-123", TenantRoleKeys: []string{"tenant.read"},
		},
		Registration: ControlPlaneRegistration{Enabled: true, AccountOrganizationID: "123", TurnstileSecretRef: SecretRef{Path: "services/{service}/turnstile", Field: "secret_key"}, TurnstileVerifyURL: "://bad"},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.registration.turnstile_verify_url")
}

func TestResolveControlPlaneSecretsResolvesTurnstileSecret(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"control-plane": map[string]any{
				"turnstile": map[string]any{"secret_key": "turnstile-secret"},
			},
		},
	}}
	resolved, err := ResolveControlPlaneSecrets(context.Background(), provider, "control-plane", ControlPlane{
		Registration: ControlPlaneRegistration{
			Enabled:            true,
			TurnstileSecretRef: SecretRef{Path: "services/{service}/turnstile", Field: "secret_key"},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "turnstile-secret", resolved.Registration.TurnstileSecret)
}

func TestResolveControlPlaneSecretsSkipsTurnstileForSiblingServices(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"control-plane": map[string]any{
				"turnstile": map[string]any{"secret_key": "turnstile-secret"},
			},
		},
	}}
	resolved, err := ResolveControlPlaneSecrets(context.Background(), provider, "scheduler", ControlPlane{
		Registration: ControlPlaneRegistration{
			Enabled:            true,
			TurnstileSecretRef: SecretRef{Path: "services/{service}/turnstile", Field: "secret_key"},
		},
	})
	require.NoError(t, err)
	assert.Empty(t, resolved.Registration.TurnstileSecret)
}

func TestLoadRejectsInlineTurnstileSecret(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	dir := t.TempDir()
	localFile := filepath.Join(dir, "config.local.yaml")
	err := os.WriteFile(localFile, []byte(
		"control_plane:\n"+
			"  registration:\n"+
			"    turnstile_secret: \"not-allowed\"\n",
	), 0o600)
	require.NoError(t, err)

	_, err = Load(context.Background(), localFile)
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.registration.turnstile_secret")
}

func TestLoadRejectsInlinePlatformMailPassword(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	dir := t.TempDir()
	localFile := filepath.Join(dir, "config.local.yaml")
	err := os.WriteFile(localFile, []byte(
		"control_plane:\n"+
			"  platform_mail:\n"+
			"    smtp:\n"+
			"      password: \"not-allowed\"\n",
	), 0o600)
	require.NoError(t, err)

	_, err = Load(context.Background(), localFile)
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.platform_mail.smtp.password")
}

func TestLoadRejectsRetiredForwardingVerificationSection(t *testing.T) {
	// A decoded struct cannot tell an absent section from an empty or disabled
	// one, so every shape of the retired section must be rejected by key presence.
	for _, testCase := range []struct {
		name string
		body string
	}{
		{"empty section", "control_plane:\n  forwarding_verification: {}\n"},
		{"disabled only", "control_plane:\n  forwarding_verification:\n    enabled: false\n"},
		{"configured", "control_plane:\n  forwarding_verification:\n    enabled: true\n    confirmation_base_url: \"https://app.example.test/verify-forwarding-destination\"\n"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Setenv("APP_ENV", "development")
			localFile := filepath.Join(t.TempDir(), "config.local.yaml")
			require.NoError(t, os.WriteFile(localFile, []byte(testCase.body), 0o600))

			_, err := Load(context.Background(), localFile)
			require.Error(t, err)
			assert.ErrorContains(t, err, "control_plane.forwarding_verification was renamed to control_plane.platform_mail")
		})
	}
}

func TestNormalizeAuthorizedSendingSources(t *testing.T) {
	normalized, err := normalizeAuthorizedSendingSources([]string{
		" 92.4.74.156 ",
		"2001:4860:4860::8888",
		"11.0.0.0/24",
		"12.0.0.0/22",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"92.4.74.156",
		"2001:4860:4860::8888",
		"11.0.0.0/24",
		"12.0.0.0/22",
	}, normalized)
}

func TestNormalizeAuthorizedSendingSourcesRejectsInvalidSets(t *testing.T) {
	tests := map[string][]string{
		"empty":           nil,
		"private":         {"10.0.0.1"},
		"unsupported":     {"11.0.0.0/23"},
		"non-canonical":   {"11.0.0.1/24"},
		"duplicate":       {"11.0.0.1", "11.0.0.1"},
		"overlap":         {"11.0.0.0/22", "11.0.1.0/24"},
		"covered address": {"11.0.0.0/24", "11.0.0.1"},
	}
	for name, sources := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := normalizeAuthorizedSendingSources(sources)
			require.Error(t, err)
		})
	}
}

func TestNormalizeAuthorizedSendingSourcesLimit(t *testing.T) {
	sources := make([]string, 0, 257)
	for i := range 256 {
		sources = append(sources, fmt.Sprintf("11.0.%d.1", i))
	}
	_, err := normalizeAuthorizedSendingSources(sources)
	require.NoError(t, err)

	sources = append(sources, "12.0.0.1")
	_, err = normalizeAuthorizedSendingSources(sources)
	require.Error(t, err)
	assert.ErrorContains(t, err, "no more than 256")
}

func TestResolveScheduler_NormalizesDefaults(t *testing.T) {
	resolved := ResolveScheduler(Scheduler{})

	assert.Equal(t, DefaultSchedulerIdentityScan, resolved.Identity.ScanIntervalSeconds)
	assert.Equal(t, DefaultSchedulerIdentityDrift, resolved.Identity.ReadyDriftIntervalSeconds)
	assert.Equal(t, DefaultSchedulerIdentityJitter, resolved.Identity.ReadyDriftJitterSeconds)
	assert.EqualValues(t, DefaultSchedulerIdentityScanLimit, resolved.Identity.ScanLimit)
	assert.EqualValues(t, DefaultSchedulerIdentityAttempts, resolved.Identity.MaxAttempts)
	assert.Equal(t, DefaultSchedulerIdentityZitadelMS, resolved.Identity.ZitadelMinIntervalMS)
	assert.Equal(t, DefaultSchedulerWorkflowLease, resolved.Workflow.LeaseTimeoutSeconds)
}

func validSMTPEgressConfig() SMTPEgress {
	return SMTPEgress{
		NodeID:                   "node-1",
		DirectMXPort:             25,
		MaxConcurrent:            1,
		AckWaitSeconds:           30,
		ConnectTimeoutSeconds:    5,
		ReadTimeoutSeconds:       5,
		WriteTimeoutSeconds:      5,
		ConnectionPoolSize:       1,
		MaxMessagesPerConnection: 10,
		MaxConnectionIdleSeconds: 30,
		BDATChunkBytes:           1024,
		BurstWindowSeconds:       60,
		MaxBurst:                 10,
		Forwarding: SMTPForwarding{
			Domain: "forward.example.test",
			ARC: SMTPForwardingARC{
				Selector:   "arc1",
				AuthServID: "smtp.example.test",
				PrivateKey: "test-private-key",
			},
			DSN: SMTPForwardingDSN{Selector: "dsn1", PrivateKey: "test-private-key"},
			SRS: HMACKeyRing{
				ActiveKID: "k1",
				Keys:      []HMACKey{{KID: "k1", Secret: "0123456789abcdef0123456789abcdef"}},
			},
		},
		Retry: SMTPEgressRetry{
			Attempt1MinSeconds: 1,
			Attempt1MaxSeconds: 2,
			Attempt2MinSeconds: 2,
			Attempt2MaxSeconds: 3,
			Attempt3MinSeconds: 3,
			Attempt3MaxSeconds: 4,
			Attempt4MinSeconds: 4,
			Attempt4MaxSeconds: 5,
			Attempt5MinSeconds: 5,
			Attempt5MaxSeconds: 6,
		},
		DestinationDefault: SMTPEgressThrottle{
			RatePerSecond:  1,
			Burst:          5,
			MaxConcurrency: 2,
			Adaptive: SMTPEgressAdaptiveThrottle{
				Enabled:           true,
				WindowSeconds:     DefaultSMTPEgressAdaptiveWindow,
				MinSamples:        DefaultSMTPEgressAdaptiveMinSamples,
				MinRateMultiplier: DefaultSMTPEgressAdaptiveMinRate,
				RecoverySeconds:   DefaultSMTPEgressAdaptiveRecovery,
			},
		},
	}
}

func validS3EgressConfig() S3Egress {
	return S3Egress{
		NodeID:                  "s3-node",
		MaxConcurrent:           1,
		AckWaitSeconds:          30,
		RequestTimeoutSeconds:   5,
		MaxPayloadBytes:         1024,
		PerBucketRatePerSecond:  DefaultS3PerBucketRate,
		PerBucketBurst:          DefaultS3PerBucketBurst,
		PerBucketMaxConcurrency: DefaultS3PerBucketConcurrency,
		Retry: SMTPEgressRetry{
			Attempt1MinSeconds: 1,
			Attempt1MaxSeconds: 2,
			Attempt2MinSeconds: 2,
			Attempt2MaxSeconds: 3,
			Attempt3MinSeconds: 3,
			Attempt3MaxSeconds: 4,
			Attempt4MinSeconds: 4,
			Attempt4MaxSeconds: 5,
			Attempt5MinSeconds: 5,
			Attempt5MaxSeconds: 6,
		},
	}
}

func validLedgerWriterConfig() LedgerWriter {
	return LedgerWriter{
		NodeID:               "ledger-node",
		BatchSize:            100,
		FlushIntervalMS:      1000,
		AckWaitSeconds:       30,
		MaxPending:           1000,
		InsertTimeoutSeconds: 5,
	}
}

func validOutboundScanConfig() OutboundScan {
	return OutboundScan{
		NodeID:                    "outbound-scan-node",
		AckWaitSeconds:            30,
		MaxPending:                100,
		MaxDeliver:                3,
		ScanTimeoutSeconds:        5,
		MaxMessageBytes:           1024,
		SweepIntervalSeconds:      60,
		FindingWindowSeconds:      3600,
		FindingMinScanned:         5,
		SpamRateHighThreshold:     0.2,
		SpamRateCriticalThreshold: 0.5,
		MalwareHighCount:          1,
		MalwareCriticalCount:      3,
	}
}

func validRawMessageHTTPConfig() RawMessageHTTP {
	return RawMessageHTTP{
		Addr:                   ":8083",
		ReadTimeoutSeconds:     5,
		WriteTimeoutSeconds:    30,
		ShutdownTimeoutSeconds: 5,
		TokenIssuer:            DefaultRawMessageTokenIssuer,
		TokenAudience:          DefaultRawMessageTokenAudience,
		MaxPayloadBytes:        1024,
		Signing: HMACKeyRing{
			ActiveKID: "k1",
			Keys: []HMACKey{
				{KID: "k1", Secret: "0123456789abcdef0123456789abcdef"},
			},
		},
	}
}
