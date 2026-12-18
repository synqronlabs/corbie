// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// OperationMetrics records a standard low-cardinality operation contract.
// Callers must restrict extra attributes to bounded enums.
type OperationMetrics struct {
	operations otelmetric.Int64Counter
	duration   otelmetric.Float64Histogram
	queueAge   otelmetric.Float64Histogram
}

// NewOperationMetrics creates standard operation, duration, and queue-age metrics.
func NewOperationMetrics(meter otelmetric.Meter, prefix string) (OperationMetrics, error) {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return OperationMetrics{}, fmt.Errorf("operation metric prefix is empty")
	}
	operations, err := meter.Int64Counter(prefix+".operations", otelmetric.WithDescription("Operation outcomes."))
	if err != nil {
		return OperationMetrics{}, fmt.Errorf("create operation counter: %w", err)
	}
	duration, err := meter.Float64Histogram(prefix+".operation_duration", otelmetric.WithDescription("Operation duration."), otelmetric.WithUnit("s"), SlowDuration())
	if err != nil {
		return OperationMetrics{}, fmt.Errorf("create operation duration: %w", err)
	}
	queueAge, err := meter.Float64Histogram(prefix+".queue_age", otelmetric.WithDescription("Queued work age when processing starts."), otelmetric.WithUnit("s"), Age())
	if err != nil {
		return OperationMetrics{}, fmt.Errorf("create queue age: %w", err)
	}
	return OperationMetrics{operations: operations, duration: duration, queueAge: queueAge}, nil
}

// RecordOperation records one completed operation and its duration.
func (m OperationMetrics) RecordOperation(ctx context.Context, operation, outcome string, duration time.Duration, attrs ...attribute.KeyValue) {
	attributes := make([]attribute.KeyValue, 0, len(attrs)+2)
	attributes = append(attributes, attribute.String("operation", operation), attribute.String("outcome", outcome))
	attributes = append(attributes, attrs...)
	options := otelmetric.WithAttributes(attributes...)
	if m.operations != nil {
		m.operations.Add(ctx, 1, options)
	}
	if m.duration != nil {
		m.duration.Record(ctx, duration.Seconds(), options)
	}
}

// RecordQueueAge records age only when the source timestamp is valid.
func (m OperationMetrics) RecordQueueAge(ctx context.Context, operation string, queuedAt time.Time, attrs ...attribute.KeyValue) {
	if m.queueAge == nil || queuedAt.IsZero() || queuedAt.Unix() <= 0 {
		return
	}
	age := max(time.Since(queuedAt), 0)
	attributes := make([]attribute.KeyValue, 0, len(attrs)+1)
	attributes = append(attributes, attribute.String("operation", operation))
	attributes = append(attributes, attrs...)
	m.queueAge.Record(ctx, age.Seconds(), otelmetric.WithAttributes(attributes...))
}
