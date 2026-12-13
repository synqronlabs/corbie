// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package outcomes

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/ledger"
	"corbie.sh/telemetry"
)

const (
	// ConsumerName is the durable consumer of OUTCOMES this service reads through.
	ConsumerName = "outcomes"
	// retryDelay is how long an outcome whose handling failed waits before it is handled again.
	retryDelay = time.Minute
)

// Notifier publishes client status notifications. *notify.Publisher implements it.
type Notifier interface {
	PublishAttempt(ctx context.Context, tenantID, listenerID, taskID string, attempt uint64, status string, body []byte) error
}

// Options are the service's dependencies. Notifications and DSN are optional: without them no
// client status is published, or no local DSN returned.
type Options struct {
	Logger        *slog.Logger
	Ledger        ledger.Publisher
	Notifications Notifier
	DSN           *DSNReturner
}

// Service consumes OUTCOMES.
type Service struct {
	logger        *slog.Logger
	ledger        ledger.Publisher
	notifications Notifier
	dsn           *DSNReturner
	now           func() time.Time
}

// New returns the service.
func New(opts Options) (*Service, error) {
	if opts.Ledger == nil {
		return nil, errors.New("outcomes: a ledger publisher is required")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{logger: logger, ledger: opts.Ledger, notifications: opts.Notifications, dsn: opts.DSN, now: time.Now}, nil
}

// ConsumerConfig returns the configuration of the service's durable consumer of OUTCOMES.
func ConsumerConfig() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Name:          ConsumerName,
		Durable:       ConsumerName,
		FilterSubject: messaging.OutcomesSubjectWildcard,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       time.Minute,
		MaxAckPending: messaging.AckPendingForConcurrency(concurrency),
		MaxDeliver:    -1,
	}
}

// concurrency is how many outcomes the service handles at once.
const concurrency = 16

// Start consumes OUTCOMES until ctx ends or the returned context is stopped.
func (s *Service) Start(ctx context.Context, client *messaging.Client) (jetstream.ConsumeContext, error) {
	consumer, err := client.StartConsumer(ctx, messaging.OutcomesStreamName, ConsumerConfig(), concurrency, s.logger, s.handleMessage)
	if err != nil {
		return nil, fmt.Errorf("outcomes: start consumer: %w", err)
	}
	return consumer, nil
}

// handleMessage handles one OUTCOMES message: a message that is not an outcome is terminated, a
// failure is retried, and a handled outcome is acknowledged.
func (s *Service) handleMessage(ctx context.Context, msg jetstream.Msg) {
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	var outcome events.DeliveryOutcome
	if err := proto.Unmarshal(msg.Data(), &outcome); err != nil {
		logger.ErrorContext(ctx, "outcomes decode failed", "subject", msg.Subject(), "err", err)
		_ = messaging.Term(ctx, logger, msg)
		return
	}
	if err := s.Handle(ctx, &outcome, msg.InProgress); err != nil {
		logger.WarnContext(ctx, "outcomes handling failed", "outcome_id", outcome.GetOutcomeId(),
			"task_id", outcome.GetMetadata().GetTaskId(), "err", err)
		_ = messaging.NakWithDelay(ctx, logger, msg, retryDelay)
		return
	}
	_ = messaging.Ack(ctx, logger, msg)
}

// Handle acts on one outcome. keepAlive, when set, extends the caller's hold on the outcome while a
// required publish is retried. An error leaves the outcome to be handled again.
func (s *Service) Handle(ctx context.Context, outcome *events.DeliveryOutcome, keepAlive func() error) error {
	if outcome.GetMetadata() == nil || outcome.GetPayload() == nil || outcome.GetOutcomeId() == "" {
		return errors.New("outcomes: outcome has no ID, metadata, or payload")
	}
	if err := s.returnDSN(ctx, outcome); err != nil {
		return err
	}
	for _, status := range statusesOf(outcome) {
		s.notify(ctx, outcome, status)
		if err := s.publishLedger(ctx, outcome, status, keepAlive); err != nil {
			return err
		}
	}
	return nil
}

// returnDSN returns a local DSN for a terminal failure that earns one.
func (s *Service) returnDSN(ctx context.Context, outcome *events.DeliveryOutcome) error {
	if s.dsn == nil || !dsnEligible(outcome) {
		return nil
	}
	if err := s.dsn.Return(ctx, outcome); err != nil {
		return fmt.Errorf("outcomes: return local DSN for task %s: %w", outcome.GetMetadata().GetTaskId(), err)
	}
	return nil
}
