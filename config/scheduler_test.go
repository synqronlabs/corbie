// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestResolveScheduler_NormalizesDefaults(t *testing.T) {
	resolved := ResolveScheduler(Scheduler{})

	assert.Equal(t, DefaultSchedulerWorkflowLease, resolved.Workflow.LeaseTimeoutSeconds)
}

func TestResolveSchedulerDKIMRotationInterval(t *testing.T) {
	assert.Equal(t, DefaultDKIMRotationIntervalDays, ResolveScheduler(Scheduler{}).DKIMRotation.IntervalDays)
	assert.Equal(t, MinDKIMRotationIntervalDays, ResolveScheduler(Scheduler{DKIMRotation: SchedulerDKIMRotation{IntervalDays: 3}}).DKIMRotation.IntervalDays,
		"an interval inside the cool-down is raised to it")
	assert.Equal(t, 90, ResolveScheduler(Scheduler{DKIMRotation: SchedulerDKIMRotation{IntervalDays: 90}}).DKIMRotation.IntervalDays)
}
