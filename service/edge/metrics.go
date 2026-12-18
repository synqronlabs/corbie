// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"context"
	"time"

	"corbie.sh/telemetry"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"corbie.sh/delivery/smtp"
)

// instrumentationName scopes the agent's metrics and spans. An agent exports them over OTLP when
// edge.telemetry is configured; without it the global providers are no-ops and delivery is
// unchanged.
const instrumentationName = "corbie.sh/edge"

// Observer records delivery outcomes, timings, and span events. It implements
// smtp.DeliveryObserver and is safe for concurrent use.
type Observer struct {
	attempts     metric.Int64Counter
	duration     metric.Float64Histogram
	queueAge     metric.Float64Histogram
	retryDelay   metric.Float64Histogram
	capacityWait metric.Float64Histogram
	tracer       trace.Tracer
}

// NewObserver creates the agent's instruments.
func NewObserver() (*Observer, error) {
	meter := otel.Meter(instrumentationName)
	attempts, err := meter.Int64Counter("corbie.edge.delivery_attempts",
		metric.WithDescription("Delivery attempts by outcome and reason."))
	if err != nil {
		return nil, err
	}
	duration, err := meter.Float64Histogram("corbie.edge.delivery_duration",
		metric.WithDescription("Time from fetching a task to publishing its result."), metric.WithUnit("s"), telemetry.SlowDuration())
	if err != nil {
		return nil, err
	}
	queueAge, err := meter.Float64Histogram("corbie.edge.queue_age",
		metric.WithDescription("Time between a task's acceptance and its delivery attempt."), metric.WithUnit("s"), telemetry.Age())
	if err != nil {
		return nil, err
	}
	retryDelay, err := meter.Float64Histogram("corbie.edge.retry_delay",
		metric.WithDescription("Delay applied to a deferred task by reason."), metric.WithUnit("s"), telemetry.Age())
	if err != nil {
		return nil, err
	}
	capacityWait, err := meter.Float64Histogram("corbie.edge.source_capacity_wait",
		metric.WithDescription("Time a pool waited for warmup, IP, or machine capacity before fetching."), metric.WithUnit("s"), telemetry.Age())
	if err != nil {
		return nil, err
	}
	return &Observer{
		attempts: attempts, duration: duration, queueAge: queueAge, retryDelay: retryDelay,
		capacityWait: capacityWait, tracer: otel.Tracer(instrumentationName),
	}, nil
}

// Tracer returns the agent's tracer, so a fetch starts the span an observation annotates.
func (o *Observer) Tracer() trace.Tracer {
	if o == nil {
		return otel.Tracer(instrumentationName)
	}
	return o.tracer
}

// ObserveDelivery records one finished task and adds one span event per remote attempt.
func (o *Observer) ObserveDelivery(ctx context.Context, observation smtp.DeliveryObservation) {
	if o == nil {
		return
	}
	outcome := observation.Outcome
	if outcome == "" {
		outcome = string(observation.Result.Status)
	}
	attrs := []attribute.KeyValue{
		attribute.String("corbie.edge.pool_id", observation.PoolID),
		attribute.String("corbie.edge.outcome", outcome),
		attribute.String("corbie.edge.reason", string(observation.Result.Reason)),
		// First attempt or retry, not the attempt number: retries of one task can run for a
		// day, and every distinct number would be its own series.
		attribute.Bool("corbie.edge.retry", observation.Attempt > 1),
	}
	o.attempts.Add(ctx, 1, metric.WithAttributes(attrs...))
	o.duration.Record(ctx, observation.Duration.Seconds(), metric.WithAttributes(attrs...))
	if observation.QueueAge > 0 {
		o.queueAge.Record(ctx, observation.QueueAge.Seconds(), metric.WithAttributes(attrs...))
	}
	if observation.RetryDelay > 0 {
		o.retryDelay.Record(ctx, observation.RetryDelay.Seconds(), metric.WithAttributes(
			attribute.String("corbie.edge.reason", string(observation.Result.Reason))))
	}
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(
		attribute.String("corbie.edge.task_id", observation.TaskID),
		attribute.String("corbie.edge.outcome", outcome),
		attribute.String("corbie.edge.reason", string(observation.Result.Reason)),
		attribute.Int("corbie.edge.attempt", int(observation.Attempt)),
	)
	for _, attempt := range observation.Result.Attempts {
		span.AddEvent("delivery.attempt", trace.WithAttributes(
			attribute.String("server.address", attempt.Host),
			attribute.String("corbie.edge.outcome", string(attempt.Status)),
			attribute.String("corbie.edge.reason", string(attempt.Reason)),
			attribute.Int("smtp.response_code", attempt.SMTPCode),
		))
	}
}

// ObserveCapacityWait records how long a pool waited before it could fetch.
func (o *Observer) ObserveCapacityWait(ctx context.Context, poolID string, wait time.Duration) {
	if o == nil || wait <= 0 {
		return
	}
	o.capacityWait.Record(ctx, wait.Seconds(), metric.WithAttributes(
		attribute.String("corbie.edge.pool_id", poolID)))
}
