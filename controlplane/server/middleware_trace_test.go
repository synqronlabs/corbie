// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestInstrumentLinksACallersTraceInsteadOfFollowingIt(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder), sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.NeverSample())))
	previousProvider, previousPropagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		otel.SetTextMapPropagator(previousPropagator)
	})

	handler := instrument(slog.New(slog.DiscardHandler), nil, func(*http.Request) string { return "/v1/test" },
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/test", nil)
	const callerTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	request.Header.Set("traceparent", "00-"+callerTrace+"-00f067aa0ba902b7-01")
	handler.ServeHTTP(httptest.NewRecorder(), request)

	// A sampled caller cannot force sampling: the server's own sampler, here never, decides.
	assert.Empty(t, recorder.Ended(), "the caller's sampled flag did not make the request sampled")

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	handler.ServeHTTP(httptest.NewRecorder(), request)
	spans := recorder.Ended()
	require.Len(t, spans, 1)
	assert.NotEqual(t, callerTrace, spans[0].SpanContext().TraceID().String(), "a new trace")
	require.Len(t, spans[0].Links(), 1)
	assert.Equal(t, callerTrace, spans[0].Links()[0].SpanContext.TraceID().String(), "linked to the caller's")
}
