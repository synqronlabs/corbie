// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveSMTPMTA_NormalizesWhitespaceAndDefaults(t *testing.T) {
	resolved, err := ResolveSMTPMTA(SMTPMTA{
		Domain: "  mx.example.test  ",
		RateLimits: SMTPMTARateLimits{
			Backend: "  VALKEY  ",
			Valkey: SMTPMTARateLimitValkey{
				Addresses: []string{"  valkey:6379  ", "  "},
				KeyPrefix: "  corbie:test:  ",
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
	assert.Equal(t, "corbie:test", resolved.RateLimits.Valkey.KeyPrefix)
	assert.Equal(t, DefaultSMTPMTARateLimitBurst, resolved.RateLimits.DefaultPolicy.Burst)
}

func TestResolveSMTPMTARejectsNegativeTLSRefreshInterval(t *testing.T) {
	_, err := ResolveSMTPMTA(SMTPMTA{
		Domain: "mx.example.test",
		TLS:    SMTPMTATLS{RefreshIntervalSeconds: -1},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp_mta.tls.refresh_interval_seconds")
}

func TestResolveSMTPMTARejectsInvalidRateLimit(t *testing.T) {
	_, err := ResolveSMTPMTA(SMTPMTA{
		Domain: "mx.example.test",
		RateLimits: SMTPMTARateLimits{
			DefaultPolicy: SMTPMTARateLimitPolicy{MessageRatePerMinute: -1},
		},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp_mta.rate_limits.default_policy.message_rate_per_minute")
}
