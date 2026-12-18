// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package bus

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/types/known/emptypb"
)

// settledMessage records how a handler settled it.
type settledMessage struct {
	fakeJetStreamMessage
	acked, nacked bool
}

func (m *settledMessage) Ack() error { m.acked = true; return nil }
func (m *settledMessage) Nak() error { m.nacked = true; return nil }

func TestSubscribeHandlerLogsAHandlerFailureBeforeNacking(t *testing.T) {
	provider := sdktrace.NewTracerProvider()
	defer func() { require.NoError(t, provider.Shutdown(context.Background())) }()
	ctx, span := provider.Tracer("test").Start(context.Background(), "process")
	defer span.End()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	durable := Durable{Stream: "SCHEDULER", Consumer: "scheduler-worker", Subject: "scheduler.jobs"}
	msg := &settledMessage{fakeJetStreamMessage: fakeJetStreamMessage{
		subject:  "scheduler.jobs",
		metadata: &jetstream.MsgMetadata{NumDelivered: 2},
	}}
	handle := subscribeHandler(logger, durable, func() *emptypb.Empty { return &emptypb.Empty{} },
		func(context.Context, *emptypb.Empty) error { return errors.New("database unavailable") })

	handle(ctx, msg)

	assert.True(t, msg.nacked)
	assert.False(t, msg.acked)
	out := logs.String()
	assert.Contains(t, out, "level=ERROR")
	assert.Contains(t, out, "messaging handler failed")
	assert.Contains(t, out, "database unavailable")
	assert.Contains(t, out, "nats_stream=SCHEDULER")
	assert.Contains(t, out, "nats_consumer=scheduler-worker")
	assert.Contains(t, out, "nats_subject=scheduler.jobs")
	assert.Contains(t, out, "nats_delivery_count=2")
	assert.Contains(t, out, "will_retry=true")
	assert.Contains(t, out, "trace_id="+trace.SpanContextFromContext(ctx).TraceID().String())
}

func TestSubscribeHandlerAcksWithoutLogging(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	msg := &settledMessage{fakeJetStreamMessage: fakeJetStreamMessage{subject: "scheduler.jobs"}}
	handle := subscribeHandler(logger, Durable{Stream: "S", Consumer: "c", Subject: "scheduler.jobs"},
		func() *emptypb.Empty { return &emptypb.Empty{} },
		func(context.Context, *emptypb.Empty) error { return nil })

	handle(context.Background(), msg)

	assert.True(t, msg.acked)
	assert.False(t, msg.nacked)
	assert.Empty(t, logs.String())
}
