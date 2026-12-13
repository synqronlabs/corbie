// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func TestParseLogLevel(t *testing.T) {
	testCases := []struct {
		name  string
		input string
		want  string
	}{
		{name: "default empty", input: "", want: "INFO"},
		{name: "debug", input: "debug", want: "DEBUG"},
		{name: "info", input: "info", want: "INFO"},
		{name: "warn", input: "warn", want: "WARN"},
		{name: "warning alias", input: "warning", want: "WARN"},
		{name: "error", input: "error", want: "ERROR"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			level, err := ParseLogLevel(tc.input)
			require.NoError(t, err)
			assert.Equal(t, tc.want, level.String())
		})
	}
}

func TestParseLogLevelRejectsUnsupportedValue(t *testing.T) {
	_, err := ParseLogLevel("verbose")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported log level")
}

func TestNewLoggerAddsBaseFields(t *testing.T) {
	var output bytes.Buffer

	logger, err := NewLogger(&output, "smtp-submission", "production", "info")
	require.NoError(t, err)

	logger.Info("hello")

	var payload map[string]any
	require.NoError(t, json.Unmarshal(output.Bytes(), &payload))
	assert.Equal(t, "smtp-submission", payload["service"])
	assert.Equal(t, "production", payload["env"])
	assert.Equal(t, "hello", payload["msg"])
}

func TestLoggerWithTraceAddsTraceFields(t *testing.T) {
	provider := sdktrace.NewTracerProvider()
	defer func() {
		_ = provider.Shutdown(context.Background())
	}()

	previousProvider := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	defer otel.SetTracerProvider(previousProvider)

	ctx, span := provider.Tracer("test").Start(context.Background(), "test-span")
	defer span.End()

	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	LoggerWithTrace(logger, ctx).Info("hello")

	var payload map[string]any
	require.NoError(t, json.Unmarshal(output.Bytes(), &payload))
	assert.NotEmpty(t, payload[LogTraceIDKey])
	assert.NotEmpty(t, payload[LogSpanIDKey])
}

func TestNewLoggerAddsTraceFieldsFromContext(t *testing.T) {
	provider := sdktrace.NewTracerProvider()
	defer func() { _ = provider.Shutdown(context.Background()) }()
	ctx, span := provider.Tracer("test").Start(context.Background(), "test-span")
	defer span.End()

	var output bytes.Buffer
	logger, err := NewLogger(&output, "test-service", "test", "info")
	require.NoError(t, err)
	logger.InfoContext(ctx, "hello")

	var payload map[string]any
	require.NoError(t, json.Unmarshal(output.Bytes(), &payload))
	assert.NotEmpty(t, payload[LogTraceIDKey])
	assert.NotEmpty(t, payload[LogSpanIDKey])
}

func TestLoggerWithTraceLeavesLoggerUntouchedWithoutSpan(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	LoggerWithTrace(logger, context.Background()).Info("hello")

	var payload map[string]any
	require.NoError(t, json.Unmarshal(output.Bytes(), &payload))
	_, hasTraceID := payload[LogTraceIDKey]
	_, hasSpanID := payload[LogSpanIDKey]
	assert.False(t, hasTraceID)
	assert.False(t, hasSpanID)
}
