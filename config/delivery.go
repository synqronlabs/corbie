// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"fmt"
	"strings"
)

// Delivery tunes how a sending service delivers over SMTP: an edge agent to recipients' MX hosts
// (edge.delivery) and relay to workspace smarthosts (relay.delivery).
type Delivery struct {
	EHLOHostname             string `koanf:"ehlo_hostname"`
	DirectMXPort             int    `koanf:"direct_mx_port"`
	ConnectTimeoutSeconds    int    `koanf:"connect_timeout_seconds"`
	ReadTimeoutSeconds       int    `koanf:"read_timeout_seconds"`
	WriteTimeoutSeconds      int    `koanf:"write_timeout_seconds"`
	ConnectionPoolSize       int    `koanf:"connection_pool_size"`
	MaxMessagesPerConnection int    `koanf:"max_messages_per_connection"`
	MaxConnectionIdleSeconds int    `koanf:"max_connection_idle_seconds"`
	BDATChunkBytes           int    `koanf:"bdat_chunk_bytes"`
	// StartTLSOpportunistic starts TLS with STARTTLS when the server offers it, and falls
	// back to plaintext when the handshake fails (RFC 7435). REQUIRETLS is enforced per message.
	StartTLSOpportunistic bool `koanf:"starttls_opportunistic"`
	// AllowPrivateDestinations lets an edge agent deliver to a local simulation sink. It is
	// only valid in development and local; Config.Load rejects it elsewhere.
	AllowPrivateDestinations bool               `koanf:"allow_private_destinations"`
	Retry                    SMTPEgressRetry    `koanf:"retry"`
	DestinationDefault       SMTPEgressThrottle `koanf:"destination_default"`
}

// deliveryDefaults returns the defaults of a Delivery section at prefix.
func deliveryDefaults(prefix string) map[string]any {
	values := map[string]any{
		"ehlo_hostname":                                    DefaultSMTPEgressEHLOHostname,
		"direct_mx_port":                                   25,
		"connect_timeout_seconds":                          30,
		"read_timeout_seconds":                             300,
		"write_timeout_seconds":                            300,
		"connection_pool_size":                             5,
		"max_messages_per_connection":                      100,
		"max_connection_idle_seconds":                      300,
		"bdat_chunk_bytes":                                 65536,
		"starttls_opportunistic":                           true,
		"retry.attempt_1_min_seconds":                      30,
		"retry.attempt_1_max_seconds":                      120,
		"retry.attempt_2_min_seconds":                      120,
		"retry.attempt_2_max_seconds":                      300,
		"retry.attempt_3_min_seconds":                      300,
		"retry.attempt_3_max_seconds":                      900,
		"retry.attempt_4_min_seconds":                      900,
		"retry.attempt_4_max_seconds":                      2700,
		"retry.attempt_5_min_seconds":                      2700,
		"retry.attempt_5_max_seconds":                      7200,
		"retry.jitter_percent":                             20,
		"destination_default.rate_per_second":              1.0,
		"destination_default.burst":                        5,
		"destination_default.max_concurrency":              2,
		"destination_default.adaptive.enabled":             true,
		"destination_default.adaptive.window_seconds":      DefaultSMTPEgressAdaptiveWindow,
		"destination_default.adaptive.min_samples":         DefaultSMTPEgressAdaptiveMinSamples,
		"destination_default.adaptive.min_rate_multiplier": DefaultSMTPEgressAdaptiveMinRate,
		"destination_default.adaptive.recovery_seconds":    DefaultSMTPEgressAdaptiveRecovery,
	}
	out := make(map[string]any, len(values))
	for key, value := range values {
		out[prefix+"."+key] = value
	}
	return out
}

// resolveDelivery validates a Delivery section named by prefix.
func resolveDelivery(prefix string, cfg Delivery) (Delivery, error) {
	cfg.EHLOHostname = strings.TrimSpace(cfg.EHLOHostname)
	if cfg.EHLOHostname == "" {
		return cfg, fmt.Errorf("%s.ehlo_hostname is required", prefix)
	}
	if cfg.DirectMXPort <= 0 || cfg.DirectMXPort > 65535 {
		return cfg, fmt.Errorf("%s.direct_mx_port must be between 1 and 65535", prefix)
	}
	for _, field := range []struct {
		name  string
		value int
	}{
		{"connect_timeout_seconds", cfg.ConnectTimeoutSeconds},
		{"read_timeout_seconds", cfg.ReadTimeoutSeconds},
		{"write_timeout_seconds", cfg.WriteTimeoutSeconds},
		{"connection_pool_size", cfg.ConnectionPoolSize},
		{"max_messages_per_connection", cfg.MaxMessagesPerConnection},
		{"max_connection_idle_seconds", cfg.MaxConnectionIdleSeconds},
		{"bdat_chunk_bytes", cfg.BDATChunkBytes},
	} {
		if field.value <= 0 {
			return cfg, fmt.Errorf("%s.%s must be positive", prefix, field.name)
		}
	}
	if err := validateRetry(prefix+".retry", cfg.Retry); err != nil {
		return cfg, err
	}
	if err := validateThrottle(prefix+".destination_default", cfg.DestinationDefault); err != nil {
		return cfg, err
	}
	return cfg, nil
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

// validateRetry checks the jitter and each attempt's delay range of the retry section at prefix.
func validateRetry(prefix string, retry SMTPEgressRetry) error {
	if retry.JitterPercent < 0 || retry.JitterPercent > 100 {
		return fmt.Errorf("%s.jitter_percent must be between 0 and 100", prefix)
	}
	if err := validateRetryRange(prefix, "attempt_1", retry.Attempt1MinSeconds, retry.Attempt1MaxSeconds); err != nil {
		return err
	}
	if err := validateRetryRange(prefix, "attempt_2", retry.Attempt2MinSeconds, retry.Attempt2MaxSeconds); err != nil {
		return err
	}
	if err := validateRetryRange(prefix, "attempt_3", retry.Attempt3MinSeconds, retry.Attempt3MaxSeconds); err != nil {
		return err
	}
	if err := validateRetryRange(prefix, "attempt_4", retry.Attempt4MinSeconds, retry.Attempt4MaxSeconds); err != nil {
		return err
	}
	return validateRetryRange(prefix, "attempt_5", retry.Attempt5MinSeconds, retry.Attempt5MaxSeconds)
}

// validateThrottle checks the per-destination throttle section at prefix.
func validateThrottle(prefix string, cfg SMTPEgressThrottle) error {
	if cfg.RatePerSecond <= 0 {
		return fmt.Errorf("%s.rate_per_second must be positive", prefix)
	}
	if cfg.Burst <= 0 {
		return fmt.Errorf("%s.burst must be positive", prefix)
	}
	if cfg.MaxConcurrency <= 0 {
		return fmt.Errorf("%s.max_concurrency must be positive", prefix)
	}
	if !cfg.Adaptive.Enabled {
		return nil
	}
	if cfg.Adaptive.WindowSeconds <= 0 {
		return fmt.Errorf("%s.adaptive.window_seconds must be positive", prefix)
	}
	if cfg.Adaptive.MinSamples <= 0 {
		return fmt.Errorf("%s.adaptive.min_samples must be positive", prefix)
	}
	if cfg.Adaptive.MinRateMultiplier <= 0 || cfg.Adaptive.MinRateMultiplier > 1 {
		return fmt.Errorf("%s.adaptive.min_rate_multiplier must be > 0 and <= 1", prefix)
	}
	if cfg.Adaptive.RecoverySeconds <= 0 {
		return fmt.Errorf("%s.adaptive.recovery_seconds must be positive", prefix)
	}
	return nil
}

func validateRetryRange(prefix, name string, minSeconds, maxSeconds int) error {
	if minSeconds <= 0 || maxSeconds <= 0 {
		return fmt.Errorf("%s.%s min and max seconds must be positive", prefix, name)
	}
	if maxSeconds < minSeconds {
		return fmt.Errorf("%s.%s max seconds must be >= min seconds", prefix, name)
	}
	return nil
}
