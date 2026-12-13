// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
)

// Scheduler holds background worker settings.
type Scheduler struct {
	Workflow     SchedulerWorkflow     `koanf:"workflow"`
	Probes       SchedulerProbes       `koanf:"probes"`
	DKIMRotation SchedulerDKIMRotation `koanf:"dkim_rotation"`
}

// SchedulerDKIMRotation controls the scheduled DKIM key rotation of verified sending domains
// (core/docs/design/dkim-rotation.md).
type SchedulerDKIMRotation struct {
	// IntervalDays is how old a domain's active DKIM key gets before the scheduler rotates it.
	// Unset takes DefaultDKIMRotationIntervalDays; it is never below MinDKIMRotationIntervalDays.
	IntervalDays int `koanf:"interval_days"`
}

// SchedulerWorkflow controls durable workflow queue claim and retry behavior.
type SchedulerWorkflow struct {
	LeaseTimeoutSeconds int `koanf:"lease_timeout_seconds"`
}

// SchedulerProbes controls the scheduler's HTTP liveness/readiness endpoint.
type SchedulerProbes struct {
	Addr string `koanf:"addr"`
}

// ResolveScheduler normalizes scheduler worker settings.
func ResolveScheduler(cfg Scheduler) Scheduler {
	if cfg.Workflow.LeaseTimeoutSeconds <= 0 {
		cfg.Workflow.LeaseTimeoutSeconds = DefaultSchedulerWorkflowLease
	}
	if strings.TrimSpace(cfg.Probes.Addr) == "" {
		cfg.Probes.Addr = DefaultSchedulerProbeAddr
	}
	if cfg.DKIMRotation.IntervalDays <= 0 {
		cfg.DKIMRotation.IntervalDays = DefaultDKIMRotationIntervalDays
	}
	cfg.DKIMRotation.IntervalDays = max(cfg.DKIMRotation.IntervalDays, MinDKIMRotationIntervalDays)
	return cfg
}
