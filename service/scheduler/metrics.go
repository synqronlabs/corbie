// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"

	"corbie.sh/telemetry"
)

type schedulerMetrics struct {
	operations        otelmetric.Int64Counter
	operationDuration otelmetric.Float64Histogram
	jobs              otelmetric.Int64Counter
	jobDuration       otelmetric.Float64Histogram
	queueAge          otelmetric.Float64Histogram
	polls             otelmetric.Int64Counter
	pollJobs          otelmetric.Int64Histogram
	enqueues          otelmetric.Int64Counter
}

func newSchedulerMetrics(meter otelmetric.Meter) (schedulerMetrics, error) {
	operations, err := meter.Int64Counter("corbie.scheduler.operations", otelmetric.WithDescription("Scheduler operation outcomes."))
	if err != nil {
		return schedulerMetrics{}, fmt.Errorf("create operation counter: %w", err)
	}
	operationDuration, err := meter.Float64Histogram("corbie.scheduler.operation_duration", otelmetric.WithDescription("Scheduler operation duration."), otelmetric.WithUnit("s"), telemetry.SlowDuration())
	if err != nil {
		return schedulerMetrics{}, fmt.Errorf("create operation duration: %w", err)
	}
	jobs, err := meter.Int64Counter("corbie.scheduler.jobs", otelmetric.WithDescription("Workflow job outcomes."))
	if err != nil {
		return schedulerMetrics{}, fmt.Errorf("create job counter: %w", err)
	}
	jobDuration, err := meter.Float64Histogram("corbie.scheduler.job_duration", otelmetric.WithDescription("Workflow job processing duration."), otelmetric.WithUnit("s"), telemetry.SlowDuration())
	if err != nil {
		return schedulerMetrics{}, fmt.Errorf("create job duration: %w", err)
	}
	queueAge, err := meter.Float64Histogram("corbie.scheduler.queue_age", otelmetric.WithDescription("Workflow job runnable age when claimed."), otelmetric.WithUnit("s"), telemetry.Age())
	if err != nil {
		return schedulerMetrics{}, fmt.Errorf("create queue age: %w", err)
	}
	polls, err := meter.Int64Counter("corbie.scheduler.polls", otelmetric.WithDescription("Workflow queue poll outcomes."))
	if err != nil {
		return schedulerMetrics{}, fmt.Errorf("create poll counter: %w", err)
	}
	pollJobs, err := meter.Int64Histogram("corbie.scheduler.poll_jobs", otelmetric.WithDescription("Runnable jobs returned per scheduler poll."), otelmetric.WithUnit("{job}"), telemetry.Count())
	if err != nil {
		return schedulerMetrics{}, fmt.Errorf("create poll job histogram: %w", err)
	}
	enqueues, err := meter.Int64Counter("corbie.scheduler.enqueues", otelmetric.WithDescription("Workflow enqueue outcomes."))
	if err != nil {
		return schedulerMetrics{}, fmt.Errorf("create enqueue counter: %w", err)
	}
	return schedulerMetrics{operations: operations, operationDuration: operationDuration, jobs: jobs, jobDuration: jobDuration, queueAge: queueAge, polls: polls, pollJobs: pollJobs, enqueues: enqueues}, nil
}

func (m schedulerMetrics) recordOperation(ctx context.Context, operation, outcome, driver string, duration time.Duration) {
	attrs := otelmetric.WithAttributes(attribute.String("operation", operation), attribute.String("outcome", outcome), attribute.String("driver", driver))
	if m.operations != nil {
		m.operations.Add(ctx, 1, attrs)
	}
	if m.operationDuration != nil {
		m.operationDuration.Record(ctx, duration.Seconds(), attrs)
	}
}

func (m schedulerMetrics) recordJob(ctx context.Context, jobType, triggerSource, outcome string, duration time.Duration) {
	attrs := otelmetric.WithAttributes(attribute.String("job_type", jobType), attribute.String("trigger_source", triggerSource), attribute.String("outcome", outcome))
	if m.jobs != nil {
		m.jobs.Add(ctx, 1, attrs)
	}
	if m.jobDuration != nil {
		m.jobDuration.Record(ctx, duration.Seconds(), attrs)
	}
}

func (m schedulerMetrics) recordQueueAge(ctx context.Context, jobType string, availableAt time.Time) {
	if m.queueAge == nil || availableAt.IsZero() {
		return
	}
	age := max(time.Since(availableAt), 0)
	m.queueAge.Record(ctx, age.Seconds(), otelmetric.WithAttributes(attribute.String("job_type", jobType)))
}

func (m schedulerMetrics) recordPoll(ctx context.Context, outcome string, jobs int) {
	if m.polls != nil {
		m.polls.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("outcome", outcome)))
	}
	if m.pollJobs != nil && outcome == "success" {
		m.pollJobs.Record(ctx, int64(jobs))
	}
}

func (m schedulerMetrics) recordEnqueue(ctx context.Context, jobType, triggerSource, outcome string) {
	if m.enqueues != nil {
		m.enqueues.Add(ctx, 1, otelmetric.WithAttributes(
			attribute.String("job_type", jobType),
			attribute.String("trigger_source", triggerSource),
			attribute.String("outcome", outcome),
		))
	}
}
