// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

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
	// ScratchDir holds the copy of each message archive is uploading, read from the spool and
	// checked before any of it reaches the bucket. It is cleared at start. Size it for
	// max_concurrent messages of max_payload_bytes.
	ScratchDir string `koanf:"scratch_dir"`
}

// ResolveS3Egress normalizes and validates object storage worker settings.
func ResolveS3Egress(cfg S3Egress) (S3Egress, error) {
	cfg, err := resolveS3EgressIdentity(cfg)
	if err != nil {
		return cfg, err
	}
	if err := validateS3EgressLimits(cfg); err != nil {
		return cfg, err
	}
	return cfg, validateS3EgressRetry(cfg.Retry)
}

// resolveS3EgressIdentity trims the worker's names and fills the node, probe, stream, and subject
// defaults.
func resolveS3EgressIdentity(cfg S3Egress) (S3Egress, error) {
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
	cfg.ScratchDir = strings.TrimSpace(cfg.ScratchDir)
	if cfg.ScratchDir == "" || !filepath.IsAbs(cfg.ScratchDir) {
		return cfg, fmt.Errorf("s3_egress.scratch_dir must be an absolute path")
	}
	cfg.ScratchDir = filepath.Clean(cfg.ScratchDir)
	return cfg, nil
}

// validateS3EgressLimits requires every concurrency, timeout, size, and per-bucket limit to be
// positive.
func validateS3EgressLimits(cfg S3Egress) error {
	if cfg.MaxConcurrent <= 0 {
		return fmt.Errorf("s3_egress.max_concurrent must be positive")
	}
	if cfg.AckWaitSeconds <= 0 {
		return fmt.Errorf("s3_egress.ack_wait_seconds must be positive")
	}
	if cfg.RequestTimeoutSeconds <= 0 {
		return fmt.Errorf("s3_egress.request_timeout_seconds must be positive")
	}
	if cfg.MaxPayloadBytes <= 0 {
		return fmt.Errorf("s3_egress.max_payload_bytes must be positive")
	}
	if cfg.PerBucketRatePerSecond <= 0 {
		return fmt.Errorf("s3_egress.per_bucket_rate_per_second must be positive")
	}
	if cfg.PerBucketBurst <= 0 {
		return fmt.Errorf("s3_egress.per_bucket_burst must be positive")
	}
	if cfg.PerBucketMaxConcurrency <= 0 {
		return fmt.Errorf("s3_egress.per_bucket_max_concurrency must be positive")
	}
	return nil
}

// validateS3EgressRetry checks the jitter and each attempt's delay range.
func validateS3EgressRetry(retry SMTPEgressRetry) error {
	if retry.JitterPercent < 0 || retry.JitterPercent > 100 {
		return fmt.Errorf("s3_egress.retry.jitter_percent must be between 0 and 100")
	}
	if err := validateS3RetryRange("attempt_1", retry.Attempt1MinSeconds, retry.Attempt1MaxSeconds); err != nil {
		return err
	}
	if err := validateS3RetryRange("attempt_2", retry.Attempt2MinSeconds, retry.Attempt2MaxSeconds); err != nil {
		return err
	}
	if err := validateS3RetryRange("attempt_3", retry.Attempt3MinSeconds, retry.Attempt3MaxSeconds); err != nil {
		return err
	}
	if err := validateS3RetryRange("attempt_4", retry.Attempt4MinSeconds, retry.Attempt4MaxSeconds); err != nil {
		return err
	}
	return validateS3RetryRange("attempt_5", retry.Attempt5MinSeconds, retry.Attempt5MaxSeconds)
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
