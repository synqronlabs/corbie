// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package outbox dispatches durable SMTP tasks created as protocol
// consequences, such as local DSNs and authenticated SRS returns.
//
// A task reaches the outbox already prepared by accept: its message is signed
// and stored in the spool, and its subject chosen. The row that holds it is
// written in the same transaction as the decision to send it, such as an SRS
// return receipt, and the dispatcher publishes it with its task-created
// ledger fact.
package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	mailledger "corbie.sh/ledger"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

const (
	instrumentationName = "corbie.sh/outbox"
	claimLease          = 5 * time.Minute
	pollInterval        = time.Second
	cleanupInterval     = time.Hour
	finishedRetention   = 30 * 24 * time.Hour
	cleanupBatch        = int32(1000)
)

// Store is the durable generated-task outbox boundary: claim, complete, retry,
// and retention cleanup. Claim ownership and attempt counts make concurrent
// dispatchers converge without duplicating durable side effects.
type Store interface {
	ClaimNextGeneratedTaskOutbox(context.Context, db.ClaimNextGeneratedTaskOutboxParams) (db.SmtpGeneratedTaskOutbox, error)
	CompleteGeneratedTaskOutbox(context.Context, db.CompleteGeneratedTaskOutboxParams) (int64, error)
	RetryGeneratedTaskOutbox(context.Context, db.RetryGeneratedTaskOutboxParams) (int64, error)
	DeleteFinishedGeneratedTaskOutbox(context.Context, db.DeleteFinishedGeneratedTaskOutboxParams) (int64, error)
}

// BacklogStore reports an owner's undispatched rows. A Store that implements it gets the backlog
// gauges.
type BacklogStore interface {
	GeneratedTaskOutboxBacklog(ctx context.Context, ownerService string) (db.GeneratedTaskOutboxBacklogRow, error)
}

// dispatches counts dispatch attempts by owner, kind, and outcome (published or retried).
var dispatches, _ = otel.Meter(instrumentationName).Int64Counter("corbie.outbox.dispatches",
	otelmetric.WithDescription("Generated task dispatches by owner, kind, and outcome."))

// registerBacklog reports the owner's backlog on every collection: a DSN or SRS return that cannot
// be published shows here as a growing count and age, not only as warning logs.
func (d *Dispatcher) registerBacklog(store BacklogStore) (otelmetric.Registration, error) {
	meter := otel.Meter(instrumentationName)
	pending, err := meter.Int64ObservableGauge("corbie.outbox.pending",
		otelmetric.WithDescription("Generated tasks written and not yet published."), otelmetric.WithUnit("{task}"))
	if err != nil {
		return nil, err
	}
	oldest, err := meter.Float64ObservableGauge("corbie.outbox.oldest_age",
		otelmetric.WithDescription("Age of the oldest generated task not yet published."), otelmetric.WithUnit("s"))
	if err != nil {
		return nil, err
	}
	owner := otelmetric.WithAttributes(attribute.String("owner", d.Owner))
	return meter.RegisterCallback(func(ctx context.Context, o otelmetric.Observer) error {
		backlog, err := store.GeneratedTaskOutboxBacklog(ctx, d.Owner)
		if err != nil {
			return fmt.Errorf("read generated task outbox backlog: %w", err)
		}
		o.ObserveInt64(pending, backlog.Pending, owner)
		o.ObserveFloat64(oldest, backlog.OldestAgeSeconds, owner)
		return nil
	}, pending, oldest)
}

// Dispatcher publishes durable generated SMTP tasks (DSNs, SRS returns) and
// their correlated ledger events. Owner scopes claim ownership; a nil store
// or publisher makes Run a no-op.
type Dispatcher struct {
	Owner     string
	Store     Store
	Publisher messaging.Publisher
	Logger    *slog.Logger
}

// Run drains the outbox on a poll interval and purges finished rows on a
// cleanup interval until the context ends. Dispatch failures are logged and
// retried; a nil dispatcher or missing dependencies returns immediately.
func (d *Dispatcher) Run(ctx context.Context) {
	if d == nil || d.Store == nil || d.Publisher == nil {
		return
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if store, ok := d.Store.(BacklogStore); ok {
		registration, err := d.registerBacklog(store)
		if err != nil {
			logger.WarnContext(ctx, "generated SMTP task outbox backlog metrics unavailable", "owner", d.Owner, "err", err)
		} else {
			defer func() { _ = registration.Unregister() }()
		}
	}
	poll := time.NewTicker(pollInterval)
	cleanup := time.NewTicker(cleanupInterval)
	defer poll.Stop()
	defer cleanup.Stop()

	d.drain(ctx, logger)
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			d.drain(ctx, logger)
		case <-cleanup.C:
			if _, err := d.Store.DeleteFinishedGeneratedTaskOutbox(ctx, db.DeleteFinishedGeneratedTaskOutboxParams{
				OwnerService: d.Owner,
				OlderThan:    time.Now().UTC().Add(-finishedRetention),
				BatchLimit:   cleanupBatch,
			}); err != nil && ctx.Err() == nil {
				logger.WarnContext(ctx, "failed to clean generated SMTP task outbox", "owner", d.Owner, "err", err)
			}
		}
	}
}

func (d *Dispatcher) drain(ctx context.Context, logger *slog.Logger) {
	for {
		processed, err := d.ProcessNext(ctx)
		if err != nil {
			if ctx.Err() == nil {
				logger.WarnContext(ctx, "generated SMTP task outbox dispatch failed", "owner", d.Owner, "err", err)
			}
			return
		}
		if !processed {
			return
		}
	}
}

// ProcessNext claims and publishes one generated task, recording a retry on
// publish failure and completing the claim on success. It reports whether
// work was done; no claimable row reports false with no error.
func (d *Dispatcher) ProcessNext(ctx context.Context) (bool, error) {
	row, err := d.Store.ClaimNextGeneratedTaskOutbox(ctx, db.ClaimNextGeneratedTaskOutboxParams{
		OwnerService: d.Owner,
		StaleBefore:  pgtype.Timestamptz{Time: time.Now().UTC().Add(-claimLease), Valid: true},
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("claim generated SMTP task: %w", err)
	}

	if err := d.dispatch(ctx, row); err != nil {
		d.countDispatch(ctx, row, "retried")
		_, retryErr := d.Store.RetryGeneratedTaskOutbox(ctx, db.RetryGeneratedTaskOutboxParams{
			DeadLetter:   false,
			AvailableAt:  time.Now().UTC().Add(retryDelay(row.AttemptCount)),
			LastError:    err.Error(),
			ID:           row.ID,
			AttemptCount: row.AttemptCount,
		})
		if retryErr != nil {
			return true, fmt.Errorf("dispatch generated SMTP task %s: %w; record retry: %w", row.ID, err, retryErr)
		}
		return true, fmt.Errorf("dispatch generated SMTP task %s: %w", row.ID, err)
	}

	d.countDispatch(ctx, row, "published")
	updated, err := d.Store.CompleteGeneratedTaskOutbox(ctx, db.CompleteGeneratedTaskOutboxParams{ID: row.ID, AttemptCount: row.AttemptCount})
	if err != nil {
		return true, fmt.Errorf("complete generated SMTP task %s: %w", row.ID, err)
	}
	if updated != 1 {
		return true, fmt.Errorf("complete generated SMTP task: stale claim")
	}
	return true, nil
}

// dispatch publishes row inside the trace of the transaction that wrote it, so a DSN or SRS return
// is part of the trace of the message that caused it.
func (d *Dispatcher) dispatch(ctx context.Context, row db.SmtpGeneratedTaskOutbox) (err error) {
	ctx, span := otel.Tracer(instrumentationName).Start(telemetry.ContextWithTraceparent(ctx, row.Traceparent), "corbie.outbox.dispatch",
		trace.WithAttributes(
			attribute.String("corbie.outbox.kind", row.Kind),
			attribute.String("corbie.outbox.task_id", row.TaskID.String()),
			attribute.Int("corbie.outbox.attempt", int(row.AttemptCount)),
		))
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()
	return d.publish(ctx, row)
}

func (d *Dispatcher) publish(ctx context.Context, row db.SmtpGeneratedTaskOutbox) error {
	// Publish audit events before the SMTP task so an observability failure never
	// causes a successfully accepted DSN task to be resent on the next attempt.
	if len(row.LedgerEventPayload) > 0 {
		var event corbiev1.MailEvent
		if err := proto.Unmarshal(row.LedgerEventPayload, &event); err != nil {
			return fmt.Errorf("decode generated ledger event: %w", err)
		}
		if err := d.Publisher.Publish(ctx, config.DefaultLedgerWriterSubject, &event, messaging.WithMessageID(event.GetEventId())); err != nil {
			return fmt.Errorf("publish generated correlated ledger event: %w", err)
		}
	}
	if len(row.TaskPayload) > 0 {
		var task corbiev1.SmtpEgressTask
		if err := proto.Unmarshal(row.TaskPayload, &task); err != nil {
			return fmt.Errorf("decode generated SMTP task: %w", err)
		}
		sourceService := mailledger.SourceSMTPEgress
		if d.Owner == "smtp-mta" {
			sourceService = mailledger.SourceSMTPMTA
		}
		if err := mailledger.PublishTaskCreated(ctx, d.Publisher, corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP, sourceService, &task, task.GetMetadata().GetMessageRef()); err != nil {
			return fmt.Errorf("publish generated SMTP task ledger event: %w", err)
		}
		if err := d.Publisher.Publish(ctx, row.Subject, &task, messaging.WithMessageID(task.GetMetadata().GetTaskId())); err != nil {
			return fmt.Errorf("publish generated SMTP task: %w", err)
		}
	}
	return nil
}

func (d *Dispatcher) countDispatch(ctx context.Context, row db.SmtpGeneratedTaskOutbox, outcome string) {
	dispatches.Add(ctx, 1, otelmetric.WithAttributes(
		attribute.String("owner", d.Owner), attribute.String("kind", row.Kind), attribute.String("outcome", outcome)))
}

func retryDelay(attempt int32) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := time.Duration(attempt) * time.Minute
	if delay > time.Hour {
		return time.Hour
	}
	return delay
}
