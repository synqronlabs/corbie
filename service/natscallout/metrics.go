// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"corbie.sh/telemetry"
)

const instrumentationName = "corbie.sh/service/natscallout"

// Every NATS client of a tier waits on these decisions, so a slow or failing callout is an outage
// of the bus for that tier.
var (
	decisions, _ = otel.Meter(instrumentationName).Int64Counter("corbie.natscallout.decisions",
		otelmetric.WithDescription("Authorization decisions by tier, outcome (admitted, refused, failed), and refusal reason."))
	decisionDuration, _ = otel.Meter(instrumentationName).Float64Histogram("corbie.natscallout.decision_duration",
		otelmetric.WithDescription("Time to answer an authorization request."), otelmetric.WithUnit("s"), telemetry.FastDuration())
)

// decision is how one authorization request ended.
type decision struct {
	outcome string
	reason  string
}

var (
	admitted = decision{outcome: "admitted"}
	failed   = decision{outcome: "failed"}
)

// refusedFor names the refusal err stands for. Reasons are a bounded set, safe as a label.
func refusedFor(err error) decision {
	reason := "other"
	switch {
	case errors.Is(err, ErrInvalidCredentials):
		reason = "invalid_credentials"
	case errors.Is(err, ErrAmbiguousCredentials):
		reason = "ambiguous_credentials"
	case errors.Is(err, ErrNotificationsDisabled):
		reason = "notifications_disabled"
	case errors.Is(err, ErrCredentialLocked):
		reason = "locked"
	case errors.Is(err, ErrUnknownAgent):
		reason = "unknown_agent"
	}
	return decision{outcome: "refused", reason: reason}
}

// startDecision starts the span of one authorization request for tier (client or hub) and returns
// the function that records how it ended.
func startDecision(ctx context.Context, tier string) (context.Context, func(*decision, error)) {
	startedAt := time.Now()
	ctx, span := otel.Tracer(instrumentationName).Start(ctx, "corbie.natscallout.authorize",
		trace.WithAttributes(attribute.String("corbie.natscallout.tier", tier)))
	return ctx, func(d *decision, err error) {
		if err != nil {
			d = &failed
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		attrs := []attribute.KeyValue{attribute.String("tier", tier), attribute.String("outcome", d.outcome)}
		if d.reason != "" {
			attrs = append(attrs, attribute.String("reason", d.reason))
		}
		span.SetAttributes(attribute.String("corbie.natscallout.outcome", d.outcome))
		span.End()
		decisions.Add(ctx, 1, otelmetric.WithAttributes(attrs...))
		decisionDuration.Record(ctx, time.Since(startedAt).Seconds(), otelmetric.WithAttributes(attrs[:2]...))
	}
}
