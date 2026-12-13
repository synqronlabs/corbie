// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"go.opentelemetry.io/otel/trace"
)

// Structured-log trace correlation keys. Emitting them on every request log
// keeps traces and error logs joinable.
const (
	defaultLogLevel = "info"
	LogTraceIDKey   = "trace_id"
	LogSpanIDKey    = "span_id"
)

// ParseLogLevel converts the configured APP_LOG_LEVEL value into a slog level.
func ParseLogLevel(level string) (slog.Level, error) {
	switch normalized := strings.ToLower(strings.TrimSpace(level)); normalized {
	case "", defaultLogLevel:
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("unsupported log level %q", level)
	}
}

// NewLogger creates a JSON slog logger with stable base service metadata.
func NewLogger(w io.Writer, serviceName, env, level string) (*slog.Logger, error) {
	parsedLevel, err := ParseLogLevel(level)
	if err != nil {
		return nil, err
	}
	if w == nil {
		w = os.Stdout
	}

	serviceName = strings.TrimSpace(serviceName)
	if serviceName == "" {
		serviceName = "unknown"
	}
	env = strings.TrimSpace(env)
	if env == "" {
		env = "unknown"
	}

	handler := traceContextHandler{handler: slog.NewJSONHandler(w, &slog.HandlerOptions{Level: parsedLevel})}
	logger := slog.New(handler)
	return logger.With("service", serviceName, "env", env), nil
}

type traceContextHandler struct {
	handler    slog.Handler
	traceIDSet bool
	spanIDSet  bool
}

// Enabled reports whether the wrapped handler logs at the given level.
func (h traceContextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.handler.Enabled(ctx, level)
}

// Handle enriches the record with trace and span IDs from the context before delegating.
func (h traceContextHandler) Handle(ctx context.Context, record slog.Record) error {
	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.IsValid() {
		return h.handler.Handle(ctx, record)
	}

	traceIDSet, spanIDSet := h.traceIDSet, h.spanIDSet
	record.Attrs(func(attr slog.Attr) bool {
		traceIDSet = traceIDSet || attr.Key == LogTraceIDKey
		spanIDSet = spanIDSet || attr.Key == LogSpanIDKey
		return !traceIDSet || !spanIDSet
	})
	record = record.Clone()
	if !traceIDSet {
		record.AddAttrs(slog.String(LogTraceIDKey, spanContext.TraceID().String()))
	}
	if !spanIDSet {
		record.AddAttrs(slog.String(LogSpanIDKey, spanContext.SpanID().String()))
	}
	return h.handler.Handle(ctx, record)
}

// WithAttrs returns a handler with additional attributes, tracking preset trace keys.
func (h traceContextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	for _, attr := range attrs {
		h.traceIDSet = h.traceIDSet || attr.Key == LogTraceIDKey
		h.spanIDSet = h.spanIDSet || attr.Key == LogSpanIDKey
	}
	h.handler = h.handler.WithAttrs(attrs)
	return h
}

// WithGroup returns a handler that groups subsequent attributes under name.
func (h traceContextHandler) WithGroup(name string) slog.Handler {
	h.handler = h.handler.WithGroup(name)
	return h
}

// FallbackLogger builds an info-level logger for startup failures before config
// has been fully resolved.
func FallbackLogger(w io.Writer, serviceName, env string) *slog.Logger {
	logger, err := NewLogger(w, serviceName, env, defaultLogLevel)
	if err == nil {
		return logger
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

// ConfigureDefaultLogger creates and registers the process-global slog logger.
func ConfigureDefaultLogger(w io.Writer, serviceName, env, level string) (*slog.Logger, error) {
	logger, err := NewLogger(w, serviceName, env, level)
	if err != nil {
		return nil, err
	}
	slog.SetDefault(logger)
	return logger, nil
}

// LoggerWithTrace enriches a slog logger with the active trace/span ids when
// the context carries a valid span context.
func LoggerWithTrace(logger *slog.Logger, ctx context.Context) *slog.Logger {
	if logger == nil {
		logger = slog.Default()
	}

	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.IsValid() {
		return logger
	}

	return logger.With(
		LogTraceIDKey, spanContext.TraceID().String(),
		LogSpanIDKey, spanContext.SpanID().String(),
	)
}
