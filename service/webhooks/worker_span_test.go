// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooks

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestRecordDeliverySpanDescribesTheResultWithoutFailingTheSpan(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")

	ctx, span := tracer.Start(context.Background(), "nats process")
	recordDeliverySpan(ctx, "wh", "sub", "delivery.attempt", result{status: 503, reason: "status 503"})
	span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, codes.Unset, spans[0].Status().Code, "a failing receiver is not a Corbie fault")
	assert.Subset(t, spans[0].Attributes(), []attribute.KeyValue{
		attribute.String("corbie.webhooks.webhook_id", "wh"),
		attribute.String("corbie.webhooks.subscription_id", "sub"),
		attribute.String("corbie.webhooks.event", "delivery.attempt"),
		attribute.Bool("corbie.webhooks.delivered", false),
		attribute.Int("http.response.status_code", 503),
		attribute.String("corbie.webhooks.reason", "status 503"),
	})
}

func TestRecordDeliverySpanFailsTheSpanForALocalFailure(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")

	ctx, span := tracer.Start(context.Background(), "nats process")
	recordDeliverySpan(ctx, "wh", "sub", "delivery.attempt", result{reason: "endpoint unavailable", cause: "https://secret.example/x", local: true})
	span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, codes.Error, spans[0].Status().Code, "Corbie never reached the receiver")
	assert.Equal(t, "endpoint unavailable", spans[0].Status().Description)
	for _, event := range spans[0].Events() {
		for _, attr := range event.Attributes {
			assert.NotContains(t, attr.Value.String(), "secret.example", "the cause stays out of the span")
		}
	}
}
