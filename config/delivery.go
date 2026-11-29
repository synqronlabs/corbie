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
	StartTLSOpportunistic bool               `koanf:"starttls_opportunistic"`
	Retry                 SMTPEgressRetry    `koanf:"retry"`
	DestinationDefault    SMTPEgressThrottle `koanf:"destination_default"`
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
