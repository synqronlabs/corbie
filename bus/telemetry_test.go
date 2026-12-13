// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package bus

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestInjectAndExtractContextUsesNATSHeaders(t *testing.T) {
	previousPropagator := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	defer otel.SetTextMapPropagator(previousPropagator)

	traceID, err := trace.TraceIDFromHex("0123456789abcdef0123456789abcdef")
	require.NoError(t, err)
	spanID, err := trace.SpanIDFromHex("0123456789abcdef")
	require.NoError(t, err)
	parent := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})

	header := nats.Header{}
	InjectContext(trace.ContextWithSpanContext(context.Background(), parent), header)
	require.NotEmpty(t, header.Get("traceparent"))

	// NATS headers are case-sensitive, while propagation header names are not.
	header["TraceParent"] = header["traceparent"]
	delete(header, "traceparent")
	extracted := trace.SpanContextFromContext(ExtractContext(context.Background(), header))
	assert.Equal(t, traceID, extracted.TraceID())
	assert.Equal(t, spanID, extracted.SpanID())
	assert.True(t, extracted.IsRemote())
}

func TestStartConsumerSpanContinuesPublishedTrace(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer func() { require.NoError(t, provider.Shutdown(context.Background())) }()
	previousProvider := otel.GetTracerProvider()
	previousPropagator := otel.GetTextMapPropagator()
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	defer otel.SetTracerProvider(previousProvider)
	defer otel.SetTextMapPropagator(previousPropagator)

	ctx, parent := provider.Tracer("test").Start(context.Background(), "publisher")
	header := nats.Header{}
	InjectContext(ctx, header)
	parent.End()

	messageCtx, span := StartConsumerSpan(context.Background(), &fakeJetStreamMessage{
		header:   header,
		subject:  "test.events",
		metadata: &jetstream.MsgMetadata{Stream: "TEST", Consumer: "worker", NumDelivered: 2},
	})
	consumerContext := trace.SpanContextFromContext(messageCtx)
	span.End()

	assert.Equal(t, trace.SpanContextFromContext(ctx).TraceID(), consumerContext.TraceID())
	spans := recorder.Ended()
	require.Len(t, spans, 2)
	assert.Equal(t, trace.SpanKindConsumer, spans[1].SpanKind())
	assert.Equal(t, spans[0].SpanContext().SpanID(), spans[1].Parent().SpanID())
}

func TestAckFailureIsReturnedAndCorrelated(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer func() { require.NoError(t, provider.Shutdown(context.Background())) }()

	ctx, span := provider.Tracer("test").Start(context.Background(), "process")
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	msg := &fakeJetStreamMessage{subject: "test.events", ackErr: errors.New("ack unavailable")}

	err := Ack(ctx, logger, msg)
	require.Error(t, err)
	span.End()
	assert.Contains(t, output.String(), "nats acknowledgement failed")
	assert.Contains(t, output.String(), trace.SpanContextFromContext(ctx).TraceID().String())
	ended := recorder.Ended()
	require.Len(t, ended, 1)
	assert.NotEmpty(t, ended[0].Events())
}

type fakeJetStreamMessage struct {
	header   nats.Header
	subject  string
	metadata *jetstream.MsgMetadata
	ackErr   error
}

func (m *fakeJetStreamMessage) Metadata() (*jetstream.MsgMetadata, error) {
	if m.metadata == nil {
		return nil, errors.New("metadata unavailable")
	}
	return m.metadata, nil
}

func (*fakeJetStreamMessage) Data() []byte                       { return nil }
func (m *fakeJetStreamMessage) Headers() nats.Header             { return m.header }
func (m *fakeJetStreamMessage) Subject() string                  { return m.subject }
func (*fakeJetStreamMessage) Reply() string                      { return "" }
func (m *fakeJetStreamMessage) Ack() error                       { return m.ackErr }
func (m *fakeJetStreamMessage) DoubleAck(context.Context) error  { return m.ackErr }
func (m *fakeJetStreamMessage) Nak() error                       { return m.ackErr }
func (m *fakeJetStreamMessage) NakWithDelay(time.Duration) error { return m.ackErr }
func (m *fakeJetStreamMessage) InProgress() error                { return m.ackErr }
func (m *fakeJetStreamMessage) Term() error                      { return m.ackErr }
func (m *fakeJetStreamMessage) TermWithReason(string) error      { return m.ackErr }
