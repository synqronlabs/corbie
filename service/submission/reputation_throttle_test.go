// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
	"corbie.sh/ratelimit"
)

type staticReputationStore struct {
	policy tenantSubmissionThrottlePolicy
}

func (s staticReputationStore) GetTenantSubmissionThrottlePolicy(context.Context, uuid.UUID) (tenantSubmissionThrottlePolicy, error) {
	return s.policy, nil
}

func TestReputationRateMultiplierClampsToMinimum(t *testing.T) {
	assert.Equal(t, 1.0, reputationRateMultiplier(100, 0.05))
	assert.Equal(t, 0.42, reputationRateMultiplier(42, 0.05))
	assert.Equal(t, 0.05, reputationRateMultiplier(0, 0.05))
}

func TestReputationThrottleCountsRecipients(t *testing.T) {
	throttle, err := newReputationThrottleFromConfig(context.Background(), config.SMTPSubmissionReputationThrottle{
		Enabled: true,
		Backend: "memory",
	}, staticReputationStore{policy: tenantSubmissionThrottlePolicy{
		BaseRecipientRatePerMinute: 1,
		Burst:                      2,
		MaxConcurrency:             1,
		MinRateMultiplier:          0.05,
		ReputationScore:            100,
	}})
	require.NoError(t, err)

	tenantID := uuid.New()
	reservation, err := throttle.Reserve(context.Background(), tenantID, 2)
	require.NoError(t, err)
	require.NoError(t, reservation.Release(context.Background()))

	_, err = throttle.Reserve(context.Background(), tenantID, 1)
	require.Error(t, err)
	assert.ErrorIs(t, err, ratelimit.ErrLimited)
}
