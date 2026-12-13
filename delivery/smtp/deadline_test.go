// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

func TestEffectiveDeadlineUsesEarlierDeliverBy(t *testing.T) {
	accepted := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	task := &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{AcceptedAtUtc: accepted.Unix()},
		Payload: &events.Payload{Envelope: &events.Envelope{
			DeliveryBy: &events.DeliveryBy{Seconds: 900, Mode: events.DeliveryByMode_DELIVERY_BY_MODE_RETURN},
		}},
	}

	deadline, err := EffectiveDeadline(task)
	require.NoError(t, err)
	assert.Equal(t, accepted.Add(15*time.Minute), deadline)
}

func TestEffectiveDeadlineCapsAt24Hours(t *testing.T) {
	accepted := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	task := &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{AcceptedAtUtc: accepted.Unix()},
		Payload: &events.Payload{Envelope: &events.Envelope{
			DeliveryBy: &events.DeliveryBy{Seconds: int64((48 * time.Hour) / time.Second), Mode: events.DeliveryByMode_DELIVERY_BY_MODE_RETURN},
		}},
	}

	deadline, err := EffectiveDeadline(task)
	require.NoError(t, err)
	assert.Equal(t, accepted.Add(24*time.Hour), deadline)
}

func TestRemainingDeliveryByRecomputesFromAcceptedAt(t *testing.T) {
	accepted := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	task := &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{AcceptedAtUtc: accepted.Unix()},
		Payload: &events.Payload{Envelope: &events.Envelope{
			DeliveryBy: &events.DeliveryBy{Seconds: 900, Mode: events.DeliveryByMode_DELIVERY_BY_MODE_RETURN},
		}},
	}

	remaining, ok, err := RemainingDeliveryBy(task, accepted.Add(5*time.Minute))
	require.NoError(t, err)
	assert.True(t, ok)
	assert.EqualValues(t, 600, remaining)
}
