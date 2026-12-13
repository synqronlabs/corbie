// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedback

import (
	"context"
	"errors"
	"math"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

const (
	reputationSourceFeedbackSignal = "feedback_signal"

	reputationMaxScore            int32 = 100
	reputationSpamComplaintWeight int32 = 10
	reputationPolicyWeight        int32 = 6
	reputationHardBounceWeight    int32 = 3
	reputationUnsubscribeWeight   int32 = 1
	reputationMaxStreakBonus            = 5

	reputationUnsubscribeWindow          = 24 * time.Hour
	reputationUnsubscribeThreshold int64 = 5
	reputationRecoveryQuietPeriod        = 24 * time.Hour
	reputationRecoverySuccesses    int64 = 100
	reputationPolicyCacheSize            = 4096
	reputationPolicyTTL                  = 30 * time.Second
)

func (s *Service) startReputationConsumer(ctx context.Context) (jetstream.ConsumeContext, error) {
	consumerName := sanitizeConsumerName(s.cfg.ConsumerName + "-reputation")
	return s.messaging.StartConsumer(ctx, config.DefaultLedgerWriterStreamName, jetstream.ConsumerConfig{
		Name:          consumerName,
		Durable:       consumerName,
		FilterSubject: config.DefaultLedgerWriterSubject,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       time.Duration(s.cfg.AckWaitSeconds) * time.Second,
		MaxAckPending: s.cfg.MaxPending,
		MaxDeliver:    10,
	}, 1, s.logger, func(messageCtx context.Context, msg jetstream.Msg) {
		startedAt := time.Now()
		outcome := "invalid"
		defer func() { s.metrics.RecordOperation(messageCtx, "reputation", outcome, time.Since(startedAt)) }()
		logger := telemetry.LoggerWithTrace(s.logger, messageCtx)
		var event events.MailEvent
		if err := proto.Unmarshal(msg.Data(), &event); err != nil {
			logger.WarnContext(messageCtx, "mail ledger reputation event decode failed", "err", err)
			_ = messaging.Term(messageCtx, logger, msg)
			return
		}
		s.metrics.RecordQueueAge(messageCtx, "reputation", time.UnixMilli(event.GetOccurredAtUnixMs()))
		if err := s.handleReputationLedgerEvent(messageCtx, &event); err != nil {
			outcome = "failed"
			logger.WarnContext(messageCtx, "mail ledger reputation processing failed", "event_id", event.GetEventId(), "err", err)
			_ = messaging.Nak(messageCtx, logger, msg)
			return
		}
		outcome = "success"
		_ = messaging.Ack(messageCtx, logger, msg)
	})
}

func (s *Service) applyReputationForFeedback(ctx context.Context, row db.FeedbackSignal) error {
	state, err := s.currentReputationState(ctx, row.TenantID)
	if err != nil {
		return err
	}
	policy, err := s.tenantReputationPolicy(ctx, row.TenantID)
	if err != nil {
		return err
	}
	delta, negativeCount, err := s.feedbackReputationDelta(ctx, row, state, policy)
	if err != nil {
		return err
	}
	if delta == 0 && negativeCount == 0 {
		return nil
	}
	return s.recordReputationEvent(ctx, reputationEventInput{
		TenantID:              row.TenantID,
		ListenerID:            row.ListenerID,
		SourceEventID:         row.SignalID,
		SourceType:            reputationSourceFeedbackSignal,
		SignalType:            row.SignalType,
		Delta:                 delta,
		NegativeFeedbackCount: negativeCount,
		OccurredAt:            row.OccurredAt,
		State:                 state,
	})
}

func (s *Service) feedbackReputationDelta(ctx context.Context, row db.FeedbackSignal, state reputationState, policy reputationPolicy) (int32, int64, error) {
	unsubscribeCount := int64(0)
	if row.SignalType == signalOneClickUnsubscribe || row.SignalType == signalListUnsubscribe {
		count, err := s.queries.CountTenantUnsubscribeFeedbackSince(ctx, db.CountTenantUnsubscribeFeedbackSinceParams{
			TenantID:   row.TenantID,
			OccurredAt: row.OccurredAt.UTC().Add(-policy.UnsubscribeWindow),
		})
		if err != nil {
			return 0, 0, err
		}
		unsubscribeCount = count
	}
	delta, negativeCount := reputationFeedbackDeltaForSignal(row.SignalType, state, unsubscribeCount, policy)
	return delta, negativeCount, nil
}

func reputationFeedbackDeltaForSignal(signalType string, state reputationState, unsubscribeCount int64, policy reputationPolicy) (int32, int64) {
	base := reputationBaseWeight(signalType, unsubscribeCount, policy)
	if base == 0 {
		return 0, 0
	}
	streakBonus := min(int(state.ConsecutiveNegativeCount), policy.NegativeStreakBonusCap)
	multiplier := 1 + (float64(streakBonus) * 0.5)
	delta := -int32(math.Ceil(float64(base) * multiplier))
	return delta, 1
}

func reputationBaseWeight(signalType string, unsubscribeCount int64, policy reputationPolicy) int32 {
	switch signalType {
	case signalSpamComplaint:
		return policy.SpamComplaintWeight
	case signalPolicyViolation:
		return policy.PolicyViolationWeight
	case signalHardBounce:
		return policy.HardBounceWeight
	case signalOneClickUnsubscribe, signalListUnsubscribe:
		if unsubscribeCount < policy.UnsubscribeThreshold {
			return 0
		}
		return policy.UnsubscribeWeight
	default:
		return 0
	}
}

func (s *Service) handleReputationLedgerEvent(ctx context.Context, event *events.MailEvent) error {
	if event == nil ||
		event.GetEventType() != events.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED ||
		event.GetDeliveryChannel() != events.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP ||
		event.GetDirection() != events.MailDirection_MAIL_DIRECTION_OUTBOUND {
		return nil
	}
	tenantID, err := uuid.Parse(event.GetTenantId())
	if err != nil {
		return nil
	}
	occurredAt := time.UnixMilli(event.GetOccurredAtUnixMs()).UTC()
	if event.GetOccurredAtUnixMs() <= 0 {
		occurredAt = time.Now().UTC()
	}
	return s.applyPositiveReputationRecovery(ctx, tenantID, occurredAt)
}

func (s *Service) applyPositiveReputationRecovery(ctx context.Context, tenantID uuid.UUID, occurredAt time.Time) error {
	state, err := s.currentReputationState(ctx, tenantID)
	if err != nil {
		return err
	}
	policy, err := s.tenantReputationPolicy(ctx, tenantID)
	if err != nil {
		return err
	}
	if state.Score >= policy.RecoveryTargetScore {
		return nil
	}
	delta := positiveReputationDelta(state, occurredAt, policy)
	_, err = s.queries.ApplyTenantReputationDelta(ctx, db.ApplyTenantReputationDeltaParams{
		TenantID:                tenantID,
		Delta:                   delta,
		SuccessfulDeliveryCount: 1,
		OccurredAt:              pgTime(occurredAt),
	})
	return err
}

func positiveReputationDelta(state reputationState, occurredAt time.Time, policy reputationPolicy) int32 {
	if state.Score >= policy.RecoveryTargetScore {
		return 0
	}
	if state.LastNegativeAt.Valid && occurredAt.UTC().Sub(state.LastNegativeAt.Time.UTC()) < policy.RecoveryQuietPeriod {
		return 0
	}
	beforePoints := state.SuccessesSinceNegative / policy.RecoverySuccessesPerPoint
	afterPoints := (state.SuccessesSinceNegative + 1) / policy.RecoverySuccessesPerPoint
	if afterPoints <= beforePoints {
		return 0
	}
	delta := int32(afterPoints - beforePoints) // #nosec G115 -- reputation points are bounded by policy
	if state.Score+delta > policy.RecoveryTargetScore {
		delta = policy.RecoveryTargetScore - state.Score
	}
	return delta
}

type reputationPolicy struct {
	RecoveryTargetScore       int32
	SpamComplaintWeight       int32
	PolicyViolationWeight     int32
	HardBounceWeight          int32
	UnsubscribeWeight         int32
	NegativeStreakBonusCap    int
	UnsubscribeWindow         time.Duration
	UnsubscribeThreshold      int64
	RecoveryQuietPeriod       time.Duration
	RecoverySuccessesPerPoint int64
}

func defaultReputationPolicy() reputationPolicy {
	return reputationPolicy{
		RecoveryTargetScore:       reputationMaxScore,
		SpamComplaintWeight:       reputationSpamComplaintWeight,
		PolicyViolationWeight:     reputationPolicyWeight,
		HardBounceWeight:          reputationHardBounceWeight,
		UnsubscribeWeight:         reputationUnsubscribeWeight,
		NegativeStreakBonusCap:    reputationMaxStreakBonus,
		UnsubscribeWindow:         reputationUnsubscribeWindow,
		UnsubscribeThreshold:      reputationUnsubscribeThreshold,
		RecoveryQuietPeriod:       reputationRecoveryQuietPeriod,
		RecoverySuccessesPerPoint: reputationRecoverySuccesses,
	}
}

func (s *Service) tenantReputationPolicy(ctx context.Context, tenantID uuid.UUID) (reputationPolicy, error) {
	if s.reputationPolicies != nil {
		if cached, ok := s.reputationPolicies.Get(tenantID); ok {
			return cached, nil
		}
	}
	row, err := s.queries.GetTenantReputationPolicy(ctx, tenantID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return defaultReputationPolicy(), nil
		}
		return reputationPolicy{}, err
	}
	policy := reputationPolicy{
		RecoveryTargetScore:       row.ReputationRecoveryTargetScore,
		SpamComplaintWeight:       row.ReputationSpamComplaintWeight,
		PolicyViolationWeight:     row.ReputationPolicyViolationWeight,
		HardBounceWeight:          row.ReputationHardBounceWeight,
		UnsubscribeWeight:         row.ReputationUnsubscribeWeight,
		NegativeStreakBonusCap:    int(row.ReputationNegativeStreakBonusCap),
		UnsubscribeWindow:         time.Duration(row.ReputationUnsubscribeWindowSeconds) * time.Second,
		UnsubscribeThreshold:      row.ReputationUnsubscribeThreshold,
		RecoveryQuietPeriod:       time.Duration(row.ReputationRecoveryQuietPeriodSeconds) * time.Second,
		RecoverySuccessesPerPoint: row.ReputationRecoverySuccessesPerPoint,
	}
	if s.reputationPolicies != nil {
		s.reputationPolicies.Add(tenantID, policy)
	}
	return policy, nil
}

type reputationState struct {
	Score                    int32
	ConsecutiveNegativeCount int32
	SuccessesSinceNegative   int64
	LastNegativeAt           pgtype.Timestamptz
}

func (s *Service) currentReputationState(ctx context.Context, tenantID uuid.UUID) (reputationState, error) {
	row, err := s.queries.GetTenantReputationState(ctx, tenantID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return reputationState{Score: reputationMaxScore}, nil
		}
		return reputationState{}, err
	}
	return reputationState{
		Score:                    row.Score,
		ConsecutiveNegativeCount: row.ConsecutiveNegativeCount,
		SuccessesSinceNegative:   row.SuccessesSinceNegative,
		LastNegativeAt:           row.LastNegativeAt,
	}, nil
}

type reputationEventInput struct {
	TenantID              uuid.UUID
	ListenerID            *uuid.UUID
	SourceEventID         uuid.UUID
	SourceType            string
	SignalType            string
	Delta                 int32
	NegativeFeedbackCount int64
	OccurredAt            time.Time
	State                 reputationState
}

func (s *Service) recordReputationEvent(ctx context.Context, input reputationEventInput) error {
	if input.TenantID == uuid.Nil() || input.SourceEventID == uuid.Nil() {
		return nil
	}
	if input.OccurredAt.IsZero() {
		input.OccurredAt = time.Now().UTC()
	}
	scoreBefore := clampReputationScore(input.State.Score)
	scoreAfter := clampReputationScore(scoreBefore + input.Delta)
	_, err := s.queries.InsertTenantReputationEvent(ctx, db.InsertTenantReputationEventParams{
		TenantID:      input.TenantID,
		ListenerID:    input.ListenerID,
		SourceEventID: input.SourceEventID,
		SourceType:    input.SourceType,
		SignalType:    optionalString(input.SignalType),
		Delta:         input.Delta,
		ScoreBefore:   &scoreBefore,
		ScoreAfter:    &scoreAfter,
		OccurredAt:    input.OccurredAt.UTC(),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	_, err = s.queries.ApplyTenantReputationDelta(ctx, db.ApplyTenantReputationDeltaParams{
		TenantID:              input.TenantID,
		Delta:                 input.Delta,
		NegativeFeedbackCount: input.NegativeFeedbackCount,
		OccurredAt:            pgTime(input.OccurredAt),
	})
	return err
}

func clampReputationScore(score int32) int32 {
	if score < 0 {
		return 0
	}
	if score > reputationMaxScore {
		return reputationMaxScore
	}
	return score
}
