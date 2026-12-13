// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"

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
	assert.Empty(t, b.Vault.KubernetesRole)
	assert.Equal(t, "kubernetes", b.Vault.KubernetesMountPath)
	assert.Equal(t, "/var/run/secrets/kubernetes.io/serviceaccount/token", b.Vault.KubernetesTokenFile)
}

func TestLoadBootstrap_KubernetesAuth(t *testing.T) {
	t.Setenv("VAULT_KUBERNETES_ROLE", "corbie-mta")
	t.Setenv("VAULT_KUBERNETES_MOUNT_PATH", "k8s-staging")
	t.Setenv("VAULT_KUBERNETES_TOKEN_FILE", "/var/run/secrets/openbao/token")

	b, err := LoadBootstrap()
	require.NoError(t, err)

	assert.Equal(t, "corbie-mta", b.Vault.KubernetesRole)
	assert.Equal(t, "k8s-staging", b.Vault.KubernetesMountPath)
	assert.Equal(t, "/var/run/secrets/openbao/token", b.Vault.KubernetesTokenFile)
	assert.Empty(t, b.Vault.RoleID)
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
			"  inbox_prefix: \"_INBOX.corbie.{service}\"\n"+
			"  tls_ca_file: \"/var/run/corbie/nats/ca.crt\"\n"+
			"  tls_server_name: \"nats.staging.internal\"\n"+
			"clickhouse:\n"+
			"  dsn_ref:\n"+
			"    path: \"services/{service}/clickhouse\"\n"+
			"    field: \"dsn\"\n"+
			"  database: \"corbie_ledger\"\n"+
			"etcd:\n"+
			"  endpoints:\n"+
			"    - \"http://localhost:12379\"\n"+
			"    - \"http://localhost:22379\"\n"+
			"  dial_timeout_seconds: 7\n"+
			"  dns_path_prefix: \"/corbie-dns\"\n"+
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
			"edge:\n"+
			"  max_concurrent: 32\n"+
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
			"scheduler:\n"+
			"  probes:\n"+
			"    addr: \":18082\"\n",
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
	assert.Equal(t, "_INBOX.corbie.{service}", cfg.NATS.InboxPrefix)
	assert.Equal(t, "/var/run/corbie/nats/ca.crt", cfg.NATS.TLSCAFile)
	assert.Equal(t, "nats.staging.internal", cfg.NATS.TLSServerName)
	assert.Empty(t, cfg.ClickHouse.DSN)
	assert.Equal(t, SecretRef{Path: "services/{service}/clickhouse", Field: "dsn"}, cfg.ClickHouse.DSNRef)
	assert.Equal(t, "corbie_ledger", cfg.ClickHouse.Database)
	assert.Equal(t, []string{"http://localhost:12379", "http://localhost:22379"}, cfg.Etcd.Endpoints)
	assert.Equal(t, 7, cfg.Etcd.DialTimeoutSeconds)
	assert.Equal(t, "/corbie-dns", cfg.Etcd.DNSPathPrefix)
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
	assert.Equal(t, 32, cfg.Edge.MaxConcurrent)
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
	assert.Equal(t, 256, cfg.Edge.MaxConcurrent)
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

func TestResolveValkeyNormalizesTLSFields(t *testing.T) {
	sourceAbuse, err := ResolveSMTPSubmissionSourceAbuse(SMTPSubmissionSourceAbuse{
		Backend: "valkey",
		Valkey: SMTPSubmissionSourceAbuseValkey{
			TLSCAFile:     "  /etc/valkey/ca.crt  ",
			TLSServerName: "  valkey.corbie-production.svc.cluster.local  ",
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "/etc/valkey/ca.crt", sourceAbuse.Valkey.TLSCAFile)
	assert.Equal(t, "valkey.corbie-production.svc.cluster.local", sourceAbuse.Valkey.TLSServerName)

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

func TestLoadAllowsPrivateDestinationsInLocal(t *testing.T) {
	t.Setenv("APP_ENV", "local")
	dir := t.TempDir()
	localFile := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(localFile, []byte(
		"script_http:\n"+
			"  allow_private_destinations: true\n"+
			"edge:\n"+
			"  delivery:\n"+
			"    allow_private_destinations: true\n",
	), 0o600))

	_, err := Load(context.Background(), localFile)
	require.NoError(t, err)
}

func TestLoadRejectsPrivateEdgeDeliveryOutsideDevelopment(t *testing.T) {
	t.Setenv("APP_ENV", "staging")
	dir := t.TempDir()
	localFile := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(localFile, []byte(
		"edge:\n"+
			"  delivery:\n"+
			"    allow_private_destinations: true\n",
	), 0o600))

	_, err := Load(context.Background(), localFile)

	require.Error(t, err)
	assert.ErrorContains(t, err, "edge.delivery.allow_private_destinations is only valid in development or local")
}
