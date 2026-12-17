// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package outcomes

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

// outcomeMsg is an OUTCOMES message that records how it was settled.
type outcomeMsg struct {
	jetstream.Msg
	data    []byte
	settled string
}

func (m *outcomeMsg) Data() []byte                     { return m.data }
func (m *outcomeMsg) Subject() string                  { return "outcomes.test" }
func (m *outcomeMsg) InProgress() error                { return nil }
func (m *outcomeMsg) Ack() error                       { m.settled = "ack"; return nil }
func (m *outcomeMsg) Term() error                      { m.settled = "term"; return nil }
func (m *outcomeMsg) NakWithDelay(time.Duration) error { m.settled = "nak"; return nil }

func TestHandleMessageCountsOutcomesByResult(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	ledger := &recordedLedger{}
	svc, err := New(Options{Ledger: ledger, Meter: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")})
	require.NoError(t, err)

	data, err := proto.Marshal(testOutcome(events.DeliveryResult_DELIVERY_RESULT_DELIVERED))
	require.NoError(t, err)
	svc.handleMessage(t.Context(), &outcomeMsg{data: data})
	// A required ledger publish retries until its context ends.
	ledger.err = errors.New("bus down")
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	svc.handleMessage(ended, &outcomeMsg{data: data})
	svc.handleMessage(t.Context(), &outcomeMsg{data: []byte("not an outcome")})

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	counts := map[string]int64{}
	for _, m := range rm.ScopeMetrics[0].Metrics {
		if m.Name != "corbie.outcomes.operations" {
			continue
		}
		for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
			outcome, _ := p.Attributes.Value(attribute.Key("outcome"))
			result, _ := p.Attributes.Value(attribute.Key("result"))
			counts[outcome.AsString()+"/"+result.AsString()] += p.Value
		}
	}
	assert.Equal(t, map[string]int64{
		"handled/DELIVERY_RESULT_DELIVERED": 1,
		"failed/DELIVERY_RESULT_DELIVERED":  1,
		"invalid/":                          1,
	}, counts)
}
