// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedback

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
	db "corbie.sh/store/postgres/gen"
)

func TestReputationFeedbackDeltaIncreasesWithNegativeStreak(t *testing.T) {
	policy := defaultReputationPolicy()

	delta, count := reputationFeedbackDeltaForSignal(signalSpamComplaint, reputationState{}, 0, policy)
	assert.EqualValues(t, -10, delta)
	assert.EqualValues(t, 1, count)

	delta, count = reputationFeedbackDeltaForSignal(signalSpamComplaint, reputationState{ConsecutiveNegativeCount: 2}, 0, policy)
	assert.EqualValues(t, -20, delta)
	assert.EqualValues(t, 1, count)
}

func TestReputationFeedbackDeltaTreatsUnsubscribeAsWeakThresholdedSignal(t *testing.T) {
	policy := defaultReputationPolicy()

	delta, count := reputationFeedbackDeltaForSignal(signalListUnsubscribe, reputationState{}, reputationUnsubscribeThreshold-1, policy)
	assert.Zero(t, delta)
	assert.Zero(t, count)

	delta, count = reputationFeedbackDeltaForSignal(signalListUnsubscribe, reputationState{}, reputationUnsubscribeThreshold, policy)
	assert.EqualValues(t, -1, delta)
	assert.EqualValues(t, 1, count)
}

func TestPositiveReputationDeltaRequiresQuietPeriodAndSuccessThreshold(t *testing.T) {
	now := time.Now().UTC()
	policy := defaultReputationPolicy()
	state := reputationState{
		Score:                  90,
		SuccessesSinceNegative: reputationRecoverySuccesses - 1,
		LastNegativeAt: pgtype.Timestamptz{
			Time:  now.Add(-reputationRecoveryQuietPeriod - time.Hour),
			Valid: true,
		},
	}

	assert.EqualValues(t, 1, positiveReputationDelta(state, now, policy))

	state.SuccessesSinceNegative = reputationRecoverySuccesses - 2
	assert.Zero(t, positiveReputationDelta(state, now, policy))

	state.SuccessesSinceNegative = reputationRecoverySuccesses - 1
	state.LastNegativeAt = pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true}
	assert.Zero(t, positiveReputationDelta(state, now, policy))
}

func TestHandleReputationLedgerEventAppliesRecoveryWithoutEventInsert(t *testing.T) {
	now := time.Now().UTC()
	tenantID := uuid.New()
	queries := &testLearningQueries{
		reputationState: db.TenantReputationState{
			TenantID:               tenantID,
			Score:                  90,
			SuccessesSinceNegative: reputationRecoverySuccesses - 1,
			LastNegativeAt: pgtype.Timestamptz{
				Time:  now.Add(-reputationRecoveryQuietPeriod - time.Hour),
				Valid: true,
			},
		},
	}
	svc := &Service{queries: queries}

	err := svc.handleReputationLedgerEvent(context.Background(), &events.MailEvent{
		EventType:        events.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED,
		DeliveryChannel:  events.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		Direction:        events.MailDirection_MAIL_DIRECTION_OUTBOUND,
		TenantId:         tenantID.String(),
		OccurredAtUnixMs: now.UnixMilli(),
	})
	require.NoError(t, err)
	assert.Empty(t, queries.reputationInserts)
	require.Len(t, queries.reputationDeltas, 1)
	assert.Equal(t, tenantID, queries.reputationDeltas[0].TenantID)
	assert.EqualValues(t, 1, queries.reputationDeltas[0].Delta)
	assert.EqualValues(t, 1, queries.reputationDeltas[0].SuccessfulDeliveryCount)
	assert.Zero(t, queries.reputationDeltas[0].NegativeFeedbackCount)
}
