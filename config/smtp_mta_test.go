package config

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
