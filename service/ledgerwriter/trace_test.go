// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ledgerwriter

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel/trace"
)

func TestWithTraceIDRecordsOnlySampledTraces(t *testing.T) {
	traceID := trace.TraceID{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}
	spanID := trace.SpanID{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}
	in := func(flags trace.TraceFlags) context.Context {
		return trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: traceID, SpanID: spanID, TraceFlags: flags,
		}))
	}

	sampled := withTraceID([]mailEventRow{{}, {}}, in(trace.FlagsSampled))
	assert.Equal(t, "0123456789abcdef0123456789abcdef", sampled[0].TraceID)
	assert.Equal(t, sampled[0].TraceID, sampled[1].TraceID, "every event of a batch message shares its trace")

	assert.Empty(t, withTraceID([]mailEventRow{{}}, in(0))[0].TraceID, "an unsampled trace was never exported")
	assert.Empty(t, withTraceID([]mailEventRow{{}}, context.Background())[0].TraceID)
}
