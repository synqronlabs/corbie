package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestResolveScheduler_NormalizesDefaults(t *testing.T) {
	resolved := ResolveScheduler(Scheduler{})

	assert.Equal(t, DefaultSchedulerWorkflowLease, resolved.Workflow.LeaseTimeoutSeconds)
}
