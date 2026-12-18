// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"corbie.sh/delivery/smtp"
)

// A suppressed task makes no attempt, so it has no transport status; its outcome still names it.
func TestObserveDeliveryNamesASuppressedOutcome(t *testing.T) {
	observer, err := NewObserver()
	require.NoError(t, err)
	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")

	ctx, span := tracer.Start(context.Background(), "corbie.edge.deliver")
	observer.ObserveDelivery(ctx, smtp.DeliveryObservation{
		TaskID: "task", Outcome: "suppressed", Result: smtp.DeliveryResult{Reason: "access_hold"},
	})
	span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	assert.Contains(t, spans[0].Attributes(), attribute.String("corbie.edge.outcome", "suppressed"))
}
