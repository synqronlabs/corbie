// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"corbie.sh/config"
	"corbie.sh/delivery"
)

func TestRetrierDelay(t *testing.T) {
	policy := delivery.NewRetryPolicy(config.SMTPEgressRetry{
		Attempt1MinSeconds: 60, Attempt1MaxSeconds: 60,
		Attempt2MinSeconds: 600, Attempt2MaxSeconds: 600,
		Attempt3MinSeconds: 600, Attempt3MaxSeconds: 600,
		Attempt4MinSeconds: 600, Attempt4MaxSeconds: 600,
		Attempt5MinSeconds: 600, Attempt5MaxSeconds: 600,
	})
	retrier := NewRetrier(policy)
	accepted := time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC)
	task := validTask(t, accepted)
	task.GetPayload().GetEnvelope().DeliveryBy = nil

	assert.Equal(t, time.Minute, retrier.Delay(task, 1, 0, accepted))
	assert.Equal(t, 15*time.Minute, retrier.Delay(task, 1, 15*time.Minute, accepted), "at least the minimum")
	assert.Equal(t, 10*time.Minute, retrier.Delay(task, 2, 0, accepted))
	assert.Equal(t, 5*time.Minute, retrier.Delay(task, 2, 0, accepted.Add(24*time.Hour-5*time.Minute)), "never past the deadline")
	assert.Equal(t, time.Second, retrier.Delay(task, 2, 0, accepted.Add(25*time.Hour)))
}
