package config

import (
	"strings"
)

// Scheduler holds background worker settings.
type Scheduler struct {
	Workflow SchedulerWorkflow `koanf:"workflow"`
	Probes   SchedulerProbes   `koanf:"probes"`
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
	return cfg
}
