// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"fmt"
	"os"
	"strings"
)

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
