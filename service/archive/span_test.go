// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package archive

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

func TestRecordArchiveOutcomeFailsOnlyFailedAndInvalidDeliveries(t *testing.T) {
	cases := map[string]codes.Code{
		"delivered": codes.Unset,
		"deferred":  codes.Unset,
		"expired":   codes.Unset,
		"failed":    codes.Error,
		"invalid":   codes.Error,
	}
	for outcome, want := range cases {
		t.Run(outcome, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")
			_, span := tracer.Start(context.Background(), "s3.egress.handle_message")
			recordArchiveOutcome(span, outcome)
			span.End()

			spans := recorder.Ended()
			require.Len(t, spans, 1)
			assert.Equal(t, want, spans[0].Status().Code)
			assert.Contains(t, spans[0].Attributes(), attribute.String("corbie.archive.outcome", outcome))
			if want == codes.Error {
				require.Len(t, spans[0].Events(), 1, "the failure is recorded as an exception event")
			}
		})
	}
}
