// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"corbie.sh/telemetry"
)

func TestOperationMetricsRecordSecondsInUsableBuckets(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	m, err := telemetry.NewOperationMetrics(meter, "corbie.test")
	require.NoError(t, err)

	m.RecordOperation(context.Background(), "process", "success", 1500*time.Millisecond)
	m.RecordQueueAge(context.Background(), "process", time.Now().Add(-2*time.Hour))

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	byName := map[string]metricdata.Metrics{}
	for _, metric := range rm.ScopeMetrics[0].Metrics {
		byName[metric.Name] = metric
	}
	require.Contains(t, byName, "corbie.test.operations")

	duration := byName["corbie.test.operation_duration"]
	assert.Equal(t, "s", duration.Unit)
	point := duration.Data.(metricdata.Histogram[float64]).DataPoints[0]
	assert.InDelta(t, 1.5, point.Sum, 1e-9)

	// Two hours lands in a finite bucket; with the SDK default it would be past 10 000 and +Inf.
	age := byName["corbie.test.queue_age"].Data.(metricdata.Histogram[float64]).DataPoints[0]
	assert.Zero(t, age.BucketCounts[len(age.BucketCounts)-1], "not in the overflow bucket")
	assert.Greater(t, age.Bounds[len(age.Bounds)-1], 2*time.Hour.Seconds())
}
