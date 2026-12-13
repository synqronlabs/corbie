// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

func TestOutcomeIDIsStablePerAttempt(t *testing.T) {
	first := OutcomeID("task-1", 1)
	assert.Equal(t, first, OutcomeID("task-1", 1))
	assert.NotEqual(t, OutcomeID("task-1", 1), OutcomeID("task-1", 2))
	assert.NotEqual(t, OutcomeID("task-1", 1), OutcomeID("task-2", 1))
}

func TestNewOutcomeRestatesTheTask(t *testing.T) {
	occurred := time.Unix(1_800_000_000, 0).UTC()
	task := validTask(t, occurred)
	task.HeaderBlock = []byte("Message-ID: <one@example.com>\r\n")
	task.InboundFailureContext = &events.InboundFailureContext{OriginalMailFrom: "origin@example.org"}
	delivery := DeliveryResult{
		Status: DeliveryStatusDeferred, SMTPCode: 451, EnhancedCode: "4.7.1", Message: "  try later  ",
		RemoteHost: "mx.example.net", Reason: ReasonSMTPTransient, TLS: true,
	}

	outcome := NewOutcome(Attempt{
		Task: task, Number: 3, OccurredAt: occurred, AgentID: "agent-1", PoolID: "pool-1", SourceIP: "192.0.2.1",
		RenderedSHA256: []byte{1, 2},
	}, ResultOf(delivery.Status), delivery)

	assert.Equal(t, OutcomeID(task.GetMetadata().GetTaskId(), 3), outcome.GetOutcomeId())
	assert.Equal(t, occurred.UnixMilli(), outcome.GetOccurredAtUnixMs())
	assert.Same(t, task.GetMetadata(), outcome.GetMetadata())
	assert.Same(t, task.GetPayload(), outcome.GetPayload())
	assert.Equal(t, task.GetHeaderBlock(), outcome.GetHeaderBlock())
	assert.Equal(t, "rcpt@example.net", outcome.GetRecipient())
	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_DEFERRED, outcome.GetResult())
	assert.Equal(t, uint32(451), outcome.GetSmtpStatusCode())
	assert.Equal(t, "4.7.1", outcome.GetEnhancedStatusCode())
	assert.Equal(t, "try later", outcome.GetDiagnostic())
	assert.Equal(t, "mx.example.net", outcome.GetRemoteHost())
	assert.True(t, outcome.GetTls())
	assert.Equal(t, string(ReasonSMTPTransient), outcome.GetReason())
	assert.Equal(t, "origin@example.org", outcome.GetInboundFailureContext().GetOriginalMailFrom())
	assert.Equal(t, []byte{1, 2}, outcome.GetRenderedSha256())
}

func TestNewOutcomeBoundsTheDiagnostic(t *testing.T) {
	long := make([]byte, 2*maxDiagnosticBytes)
	for i := range long {
		long[i] = 'x'
	}
	outcome := NewOutcome(Attempt{Task: validTask(t, time.Now()), Number: 1}, events.DeliveryResult_DELIVERY_RESULT_FAILED,
		DeliveryResult{Status: DeliveryStatusFailed, Message: string(long)})
	assert.Len(t, outcome.GetDiagnostic(), maxDiagnosticBytes)
}

func TestNewOutcomeWithoutDeliveryHasNoReason(t *testing.T) {
	outcome := NewOutcome(Attempt{Task: validTask(t, time.Now()), Number: 1}, events.DeliveryResult_DELIVERY_RESULT_SUPPRESSED, DeliveryResult{})
	assert.Empty(t, outcome.GetReason())
	assert.Zero(t, outcome.GetSmtpStatusCode())
}

func TestResultOf(t *testing.T) {
	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_DELIVERED, ResultOf(DeliveryStatusDelivered))
	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_FAILED, ResultOf(DeliveryStatusFailed))
	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_DEFERRED, ResultOf(DeliveryStatusDeferred))
}
