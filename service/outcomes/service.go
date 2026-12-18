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
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/ledger"
	mailnotify "corbie.sh/notify"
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
	PublishAttempt(ctx context.Context, attempt mailnotify.Attempt, body []byte) error
}

// Options are the service's dependencies. Notifications and DSN are optional: without them no
// client status is published, or no local DSN returned.
type Options struct {
	Logger *slog.Logger
	// Meter records the service's metrics; nil uses the global meter provider.
	Meter         otelmetric.Meter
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
	metrics       telemetry.OperationMetrics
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
	meter := opts.Meter
	if meter == nil {
		meter = otel.Meter("corbie.sh/service/outcomes")
	}
	metrics, err := telemetry.NewOperationMetrics(meter, "corbie.outcomes")
	if err != nil {
		return nil, fmt.Errorf("outcomes: metrics: %w", err)
	}
	return &Service{logger: logger, ledger: opts.Ledger, notifications: opts.Notifications, dsn: opts.DSN, metrics: metrics, now: time.Now}, nil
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
	startedAt := time.Now()
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	var outcome events.DeliveryOutcome
	if err := proto.Unmarshal(msg.Data(), &outcome); err != nil {
		logger.ErrorContext(ctx, "outcomes decode failed", "subject", msg.Subject(), "err", err)
		s.fail(ctx, err)
		s.metrics.RecordOperation(ctx, "handle", "invalid", time.Since(startedAt))
		_ = messaging.Term(ctx, logger, msg)
		return
	}
	// The result is a bounded enum: delivered, deferred, failed, and the like.
	result := attribute.String("result", outcome.GetResult().String())
	if occurred := outcome.GetOccurredAtUnixMs(); occurred > 0 {
		s.metrics.RecordQueueAge(ctx, "handle", time.UnixMilli(occurred), result)
	}
	if err := s.Handle(ctx, &outcome, msg.InProgress); err != nil {
		logger.WarnContext(ctx, "outcomes handling failed; will retry", "outcome_id", outcome.GetOutcomeId(),
			"task_id", outcome.GetMetadata().GetTaskId(), "err", err)
		s.fail(ctx, err)
		s.metrics.RecordOperation(ctx, "handle", "failed", time.Since(startedAt), result)
		_ = messaging.NakWithDelay(ctx, logger, msg, retryDelay)
		return
	}
	s.metrics.RecordOperation(ctx, "handle", "handled", time.Since(startedAt), result)
	_ = messaging.Ack(ctx, logger, msg)
}

// fail marks the message's span failed.
func (s *Service) fail(ctx context.Context, err error) {
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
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
	startedAt := time.Now()
	if err := s.dsn.Return(ctx, outcome); err != nil {
		s.metrics.RecordOperation(ctx, "return_dsn", "failed", time.Since(startedAt))
		return fmt.Errorf("outcomes: return local DSN for task %s: %w", outcome.GetMetadata().GetTaskId(), err)
	}
	s.metrics.RecordOperation(ctx, "return_dsn", "returned", time.Since(startedAt))
	return nil
}
