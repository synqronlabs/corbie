// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ledgerwriter

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	messaging "corbie.sh/bus"
)

var (
	testTraceID = trace.TraceID{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}
	testSpanID  = trace.SpanID{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}
)

func publisherContext(flags trace.TraceFlags) trace.SpanContext {
	return trace.NewSpanContext(trace.SpanContextConfig{TraceID: testTraceID, SpanID: testSpanID, TraceFlags: flags})
}

func TestWithTraceIDRecordsOnlySampledTraces(t *testing.T) {
	sampled := withTraceID([]mailEventRow{{}, {}}, publisherContext(trace.FlagsSampled))
	assert.Equal(t, "0123456789abcdef0123456789abcdef", sampled[0].TraceID)
	assert.Equal(t, sampled[0].TraceID, sampled[1].TraceID, "every event of a batch message shares its trace")

	assert.Empty(t, withTraceID([]mailEventRow{{}}, publisherContext(0))[0].TraceID, "an unsampled trace was never exported")
	assert.Empty(t, withTraceID([]mailEventRow{{}}, trace.SpanContext{})[0].TraceID)
}

// headerMsg is a JetStream message with only headers, enough to read its trace context.
type headerMsg struct {
	jetstream.Msg
	header nats.Header
}

func (m headerMsg) Headers() nats.Header { return m.header }

// Only the message headers count: a publisher that sent no trace gets no trace ID, and an unsampled
// publisher stays unsampled whatever the writer samples.
func TestPublisherSpanContextComesFromTheHeadersAlone(t *testing.T) {
	previous := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(previous) })

	assert.False(t, publisherSpanContext(headerMsg{header: nats.Header{}}).IsValid())

	header := nats.Header{}
	messaging.InjectContext(trace.ContextWithSpanContext(context.Background(), publisherContext(0)), header)
	unsampled := publisherSpanContext(headerMsg{header: header})
	assert.Equal(t, testTraceID, unsampled.TraceID())
	assert.False(t, unsampled.IsSampled(), "the publisher's sampling decision is kept")
}
