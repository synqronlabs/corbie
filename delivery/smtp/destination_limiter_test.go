// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
)

func TestDestinationLimiterRateLimitsAcrossDestinationScopes(t *testing.T) {
	now := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	limiter := NewDestinationLimiter(config.SMTPEgressThrottle{
		RatePerSecond:  1,
		Burst:          1,
		MaxConcurrency: 10,
	})

	reservation, wait := limiter.Reserve("192.0.2.10", "Example.COM", "mx1.example.com.", now)
	require.Zero(t, wait)
	reservation.Release()

	_, wait = limiter.Reserve("192.0.2.10", "example.com", "mx2.example.com", now)
	assert.Equal(t, time.Second, wait)
}

func TestDestinationLimiterReleasesConcurrency(t *testing.T) {
	now := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	limiter := NewDestinationLimiter(config.SMTPEgressThrottle{
		RatePerSecond:  100,
		Burst:          10,
		MaxConcurrency: 1,
	})

	reservation, wait := limiter.Reserve("192.0.2.10", "example.com", "mx1.example.com", now)
	require.Zero(t, wait)

	_, wait = limiter.Reserve("192.0.2.10", "example.com", "mx1.example.com", now)
	assert.Equal(t, time.Second, wait)

	reservation.Release()
	_, wait = limiter.Reserve("192.0.2.10", "example.com", "mx1.example.com", now)
	assert.Zero(t, wait)
}

func TestDestinationLimiterAppliesDomainCooldownForRatePolicy(t *testing.T) {
	now := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	limiter := NewDestinationLimiter(config.SMTPEgressThrottle{
		RatePerSecond:  100,
		Burst:          10,
		MaxConcurrency: 10,
	})

	cooldown := limiter.ApplyResult("192.0.2.10", "example.com", "mx1.example.com", DeliveryResult{
		Status:       DeliveryStatusDeferred,
		SMTPCode:     451,
		EnhancedCode: "4.7.0",
	}, now)
	require.Equal(t, 30*time.Minute, cooldown)

	_, wait := limiter.Reserve("192.0.2.10", "example.com", "mx2.example.com", now.Add(time.Minute))
	assert.Equal(t, 29*time.Minute, wait)
}

func TestDestinationLimiterAppliesHostCooldownFor421(t *testing.T) {
	now := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	limiter := NewDestinationLimiter(config.SMTPEgressThrottle{
		RatePerSecond:  100,
		Burst:          10,
		MaxConcurrency: 10,
	})

	cooldown := limiter.ApplyResult("192.0.2.10", "example.com", "mx1.example.com", DeliveryResult{
		Status:   DeliveryStatusDeferred,
		SMTPCode: 421,
	}, now)
	require.Equal(t, 15*time.Minute, cooldown)

	_, wait := limiter.Reserve("192.0.2.10", "example.com", "mx2.example.com", now)
	assert.Zero(t, wait)

	_, wait = limiter.Reserve("192.0.2.10", "example.com", "mx1.example.com", now.Add(time.Minute))
	assert.Equal(t, 14*time.Minute, wait)
}

func TestDestinationLimiterAdaptiveEscalatesByRollingFailureRatio(t *testing.T) {
	now := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		failures int
		want     int
	}{
		{name: "twenty percent", failures: 2, want: 1},
		{name: "thirty five percent", failures: 4, want: 2},
		{name: "fifty percent", failures: 5, want: 3},
		{name: "seventy percent", failures: 7, want: 4},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			limiter := NewDestinationLimiter(adaptiveThrottle())
			for i, failure := range adaptiveFailurePattern(tt.failures, 10) {
				result := DeliveryResult{Status: DeliveryStatusDelivered}
				if failure {
					result = adaptiveRateLimitResult()
				}
				limiter.ApplyResult("192.0.2.10", "example.com", "mx1.example.com", result, now.Add(time.Duration(i)*time.Second))
			}

			assert.Equal(t, tt.want, limiter.buckets["domain:example.com"].adaptiveLevel)
		})
	}
}

func TestDestinationLimiterAdaptiveEscalatesAfterConsecutiveStrongFailures(t *testing.T) {
	now := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	limiter := NewDestinationLimiter(adaptiveThrottle())

	for i := range 3 {
		limiter.ApplyResult("192.0.2.10", "example.com", "mx1.example.com", adaptiveRateLimitResult(), now.Add(time.Duration(i)*time.Second))
	}

	assert.Equal(t, 4, limiter.buckets["domain:example.com"].adaptiveLevel)
}

func TestDestinationLimiterAdaptiveIgnoresTerminalFailures(t *testing.T) {
	now := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	limiter := NewDestinationLimiter(adaptiveThrottle())

	limiter.ApplyResult("192.0.2.10", "example.com", "mx1.example.com", DeliveryResult{
		Status:   DeliveryStatusFailed,
		SMTPCode: 550,
	}, now)

	assert.Nil(t, limiter.buckets["domain:example.com"])
}

func TestDestinationLimiterAdaptive421IsHostScoped(t *testing.T) {
	now := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	cfg := adaptiveThrottle()
	cfg.Adaptive.MinSamples = 1
	limiter := NewDestinationLimiter(cfg)

	limiter.ApplyResult("192.0.2.10", "example.com", "mx1.example.com", DeliveryResult{
		Status:   DeliveryStatusDeferred,
		SMTPCode: 421,
	}, now)

	assert.Nil(t, limiter.buckets["domain:example.com"])
	assert.Equal(t, 4, limiter.buckets["host:mx1.example.com"].adaptiveLevel)

	_, wait := limiter.Reserve("192.0.2.10", "example.com", "mx2.example.com", now)
	assert.Zero(t, wait)
}

func TestDestinationLimiterAdaptiveRatePolicyAffectsDomainScope(t *testing.T) {
	now := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	cfg := adaptiveThrottle()
	cfg.Adaptive.MinSamples = 1
	limiter := NewDestinationLimiter(cfg)

	limiter.ApplyResult("192.0.2.10", "example.com", "mx1.example.com", adaptiveRateLimitResult(), now)

	assert.Equal(t, 4, limiter.buckets["domain:example.com"].adaptiveLevel)
	assert.Equal(t, 4, limiter.buckets["source_domain:192.0.2.10|example.com"].adaptiveLevel)
	assert.Equal(t, 4, limiter.buckets["host:mx1.example.com"].adaptiveLevel)
	assert.Equal(t, 4, limiter.buckets["source_host:192.0.2.10|mx1.example.com"].adaptiveLevel)
}

func TestDestinationLimiterAdaptiveTightensConcurrencyAndRecoversGradually(t *testing.T) {
	now := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	cfg := adaptiveThrottle()
	cfg.Adaptive.MinSamples = 1
	limiter := NewDestinationLimiter(cfg)

	limiter.ApplyResult("192.0.2.10", "example.com", "mx1.example.com", adaptiveRateLimitResult(), now)
	require.Equal(t, 4, limiter.buckets["domain:example.com"].adaptiveLevel)

	reservation, wait := limiter.Reserve("192.0.2.10", "example.com", "mx1.example.com", now.Add(time.Hour))
	require.Zero(t, wait)
	defer reservation.Release()

	_, wait = limiter.Reserve("192.0.2.10", "example.com", "mx1.example.com", now.Add(time.Hour))
	assert.Equal(t, time.Second, wait)
	assert.Equal(t, 3, limiter.buckets["domain:example.com"].adaptiveLevel)
}

func TestDestinationLimiterAdaptiveDisabledKeepsStaticConcurrency(t *testing.T) {
	now := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	cfg := adaptiveThrottle()
	cfg.Adaptive.Enabled = false
	limiter := NewDestinationLimiter(cfg)

	limiter.ApplyResult("192.0.2.10", "example.com", "mx1.example.com", adaptiveRateLimitResult(), now)
	later := now.Add(time.Hour)

	first, wait := limiter.Reserve("192.0.2.10", "example.com", "mx1.example.com", later)
	require.Zero(t, wait)
	defer first.Release()
	second, wait := limiter.Reserve("192.0.2.10", "example.com", "mx1.example.com", later)
	require.Zero(t, wait)
	defer second.Release()
	_, wait = limiter.Reserve("192.0.2.10", "example.com", "mx1.example.com", later)
	assert.Equal(t, time.Second, wait)
}

func adaptiveThrottle() config.SMTPEgressThrottle {
	return config.SMTPEgressThrottle{
		RatePerSecond:  100,
		Burst:          10,
		MaxConcurrency: 2,
		Adaptive: config.SMTPEgressAdaptiveThrottle{
			Enabled:           true,
			WindowSeconds:     600,
			MinSamples:        10,
			MinRateMultiplier: 0.10,
			RecoverySeconds:   120,
		},
	}
}

func adaptiveRateLimitResult() DeliveryResult {
	return DeliveryResult{
		Status:       DeliveryStatusDeferred,
		SMTPCode:     451,
		EnhancedCode: "4.7.0",
	}
}

func adaptiveFailurePattern(failures, total int) []bool {
	pattern := make([]bool, 0, total)
	remainingFailures := failures
	remainingSuccesses := total - failures
	for len(pattern) < total {
		if remainingFailures > 0 {
			pattern = append(pattern, true)
			remainingFailures--
		}
		if remainingFailures > 0 && remainingFailures > remainingSuccesses {
			pattern = append(pattern, true)
			remainingFailures--
		}
		if remainingSuccesses > 0 {
			pattern = append(pattern, false)
			remainingSuccesses--
		}
	}
	return pattern[:total]
}
