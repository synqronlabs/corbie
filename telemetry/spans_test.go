// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"corbie.sh/telemetry"
)

func TestRecordSpanErrorMarksSpanFailed(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")

	_, failed := tracer.Start(context.Background(), "failed")
	telemetry.RecordSpanError(failed, errors.New("boom"))
	failed.End()
	_, ok := tracer.Start(context.Background(), "ok")
	telemetry.RecordSpanError(ok, nil)
	ok.End()

	spans := recorder.Ended()
	require.Len(t, spans, 2)
	assert.Equal(t, codes.Error, spans[0].Status().Code)
	assert.Equal(t, "boom", spans[0].Status().Description)
	require.Len(t, spans[0].Events(), 1)
	assert.Equal(t, codes.Unset, spans[1].Status().Code)
	assert.Empty(t, spans[1].Events())
}

func TestMailboxSpanAttributesNeverCarryTheAddress(t *testing.T) {
	attrs := telemetry.MailboxSpanAttributes("corbie.smtp.recipient", "Alice@Example.COM")

	assert.Equal(t, []attribute.KeyValue{
		attribute.String("corbie.smtp.recipient_hash", telemetry.HashLogValue("alice@example.com")),
		attribute.String("corbie.smtp.recipient_domain", "example.com"),
	}, attrs)
	for _, attr := range attrs {
		assert.NotContains(t, attr.Value.AsString(), "alice")
	}
	assert.Empty(t, telemetry.MailboxSpanAttributes("corbie.smtp.recipient", " "))
}
