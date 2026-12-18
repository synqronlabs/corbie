// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package outbox

import (
	"context"
	"errors"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"google.golang.org/protobuf/proto"

	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
	db "corbie.sh/store/postgres/gen"
)

type backlogStore struct{ testStore }

func (backlogStore) GeneratedTaskOutboxBacklog(context.Context, string) (db.GeneratedTaskOutboxBacklogRow, error) {
	return db.GeneratedTaskOutboxBacklogRow{Pending: 3, OldestAgeSeconds: 7200}, nil
}

// The instruments use the global meter provider, which forwards to the first provider set; no
// other test in this package sets one.
func TestDispatcherReportsBacklogAndDispatches(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))

	event, err := proto.Marshal(&corbiev1.MailEvent{EventId: uuid.New().String()})
	require.NoError(t, err)
	store := &backlogStore{testStore{row: db.SmtpGeneratedTaskOutbox{ID: uuid.New(), Kind: "srs_return", LedgerEventPayload: event, AttemptCount: 1}}}
	dispatcher := &Dispatcher{Owner: "smtp-mta", Store: store, Publisher: &testPublisher{err: errors.New("bus down")}}
	registration, err := dispatcher.registerBacklog(store)
	require.NoError(t, err)
	t.Cleanup(func() { _ = registration.Unregister() })
	_, err = dispatcher.ProcessNext(t.Context())
	require.Error(t, err)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	byName := map[string]metricdata.Aggregation{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			byName[m.Name] = m.Data
		}
	}
	assert.EqualValues(t, 3, byName["corbie.outbox.pending"].(metricdata.Gauge[int64]).DataPoints[0].Value)
	assert.InDelta(t, 7200, byName["corbie.outbox.oldest_age"].(metricdata.Gauge[float64]).DataPoints[0].Value, 1e-9)
	dispatched := byName["corbie.outbox.dispatches"].(metricdata.Sum[int64]).DataPoints
	require.Len(t, dispatched, 1)
	outcome, _ := dispatched[0].Attributes.Value(attribute.Key("outcome"))
	assert.Equal(t, "retried", outcome.AsString())
}
