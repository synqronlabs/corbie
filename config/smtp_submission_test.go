// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
			KeyPrefix: "  corbie:test:  ",
		},
	})
	require.NoError(t, err)

	assert.Equal(t, "valkey", resolved.Backend)
	assert.Equal(t, []string{"valkey:6379"}, resolved.Valkey.Addresses)
	assert.Equal(t, "corbie:test", resolved.Valkey.KeyPrefix)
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

func TestResolveSMTPSubmissionProxyProtocolParsesTrustedProxies(t *testing.T) {
	resolved, err := ResolveSMTPSubmission(SMTPSubmission{
		Domain:        "submission.example.test",
		ProxyProtocol: SMTPSubmissionProxyProtocol{TrustedProxies: []string{" 10.42.1.7/16 ", "2001:db8::/32"}},
	})
	require.NoError(t, err)
	assert.Equal(t, []netip.Prefix{netip.MustParsePrefix("10.42.0.0/16"), netip.MustParsePrefix("2001:db8::/32")}, resolved.ProxyProtocol.Proxies)

	resolved, err = ResolveSMTPSubmission(SMTPSubmission{Domain: "submission.example.test"})
	require.NoError(t, err)
	assert.Empty(t, resolved.ProxyProtocol.Proxies)
}

func TestResolveSMTPSubmissionProxyProtocolRejectsAddressWithoutPrefix(t *testing.T) {
	for _, raw := range []string{"10.42.0.1", "proxy.example.test", ""} {
		_, err := ResolveSMTPSubmission(SMTPSubmission{
			Domain:        "submission.example.test",
			ProxyProtocol: SMTPSubmissionProxyProtocol{TrustedProxies: []string{raw}},
		})
		require.ErrorContains(t, err, "smtp_submission.proxy_protocol.trusted_proxies", raw)
	}
}

func TestResolveSMTPSubmissionProxyProtocolUnmapsIPv4MappedPrefixes(t *testing.T) {
	resolved, err := ResolveSMTPSubmission(SMTPSubmission{
		Domain:        "submission.example.test",
		ProxyProtocol: SMTPSubmissionProxyProtocol{TrustedProxies: []string{"::ffff:127.0.0.0/104", "::ffff:10.42.0.7/128"}},
	})
	require.NoError(t, err)
	assert.Equal(t, []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("10.42.0.7/32")}, resolved.ProxyProtocol.Proxies)

	_, err = ResolveSMTPSubmission(SMTPSubmission{
		Domain:        "submission.example.test",
		ProxyProtocol: SMTPSubmissionProxyProtocol{TrustedProxies: []string{"::ffff:0:0/80"}},
	})
	require.ErrorContains(t, err, "/96 or longer")
}
