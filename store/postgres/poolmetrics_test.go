// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

type fakeStats struct{}

func (fakeStats) AcquiredConns() int32                { return 7 }
func (fakeStats) IdleConns() int32                    { return 2 }
func (fakeStats) ConstructingConns() int32            { return 1 }
func (fakeStats) MaxConns() int32                     { return 10 }
func (fakeStats) EmptyAcquireCount() int64            { return 3 }
func (fakeStats) EmptyAcquireWaitTime() time.Duration { return 1500 * time.Millisecond }
func (fakeStats) CanceledAcquireCount() int64         { return 1 }

func TestPoolMetricsReportSaturation(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	require.NoError(t, registerPoolMetrics(meter, func() poolStats { return fakeStats{} }))

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	got := map[string]metricdata.Aggregation{}
	for _, m := range rm.ScopeMetrics[0].Metrics {
		got[m.Name] = m.Data
	}

	connections := got["corbie.postgres.pool.connections"].(metricdata.Sum[int64])
	byState := map[string]int64{}
	for _, p := range connections.DataPoints {
		state, _ := p.Attributes.Value(attribute.Key("state"))
		byState[state.AsString()] = p.Value
	}
	assert.Equal(t, map[string]int64{"used": 7, "idle": 2, "constructing": 1}, byState)
	assert.Equal(t, int64(10), got["corbie.postgres.pool.max_connections"].(metricdata.Sum[int64]).DataPoints[0].Value)
	assert.Equal(t, int64(3), got["corbie.postgres.pool.empty_acquires"].(metricdata.Sum[int64]).DataPoints[0].Value)
	assert.InDelta(t, 1.5, got["corbie.postgres.pool.empty_acquire_wait"].(metricdata.Sum[float64]).DataPoints[0].Value, 1e-9)
	assert.Equal(t, int64(1), got["corbie.postgres.pool.canceled_acquires"].(metricdata.Sum[int64]).DataPoints[0].Value)
}
