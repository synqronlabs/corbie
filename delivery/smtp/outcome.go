// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"strconv"
	"strings"
	"time"

	"uuid"

	"corbie.sh/uuidutil"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

// The contract between a sender and outcomes (core/docs/design/delivery.md): a sender publishes one
// DeliveryOutcome per attempt of a task before it acknowledges the task, and outcomes acts only on
// what the outcome carries.

// maxDiagnosticBytes bounds the remote server's reply text an outcome carries.
const maxDiagnosticBytes = 512

// outcomeNamespace derives outcome IDs, so one attempt of a task always has the same one.
var outcomeNamespace = uuid.MustParse("6f3d2a7e-6c1b-4b8e-9d0a-5e2f7c4b1a93")

// Attempt is where and when one attempt of a task ran.
type Attempt struct {
	Task *events.SmtpEgressTask
	// Number is the task's JetStream delivery count: 1 for the first attempt.
	Number     uint32
	OccurredAt time.Time
	AgentID    string
	PoolID     string
	SourceIP   string
	// RenderedSHA256 is the SHA-256 of the header block followed by the stored message, set when the
	// message was read to be sent.
	RenderedSHA256 []byte
}

// OutcomeID returns the stable ID of a task's attempt.
func OutcomeID(taskID string, attempt uint32) string {
	return uuidutil.NewSHA1(outcomeNamespace, []byte(taskID+"/"+strconv.FormatUint(uint64(attempt), 10))).String()
}

// NewOutcome returns the outcome of an attempt whose result is result. delivery is the delivery
// core's result when the sender started delivery, and zero otherwise; its status decides nothing
// here, so a sender sets result from it with ResultOf.
func NewOutcome(attempt Attempt, result events.DeliveryResult, delivery DeliveryResult) *events.DeliveryOutcome {
	task := attempt.Task
	outcome := &events.DeliveryOutcome{
		OutcomeId:             OutcomeID(task.GetMetadata().GetTaskId(), attempt.Number),
		OccurredAtUnixMs:      attempt.OccurredAt.UnixMilli(),
		Metadata:              task.GetMetadata(),
		Payload:               task.GetPayload(),
		HeaderBlock:           task.GetHeaderBlock(),
		Recipient:             firstRecipient(task),
		Result:                result,
		Attempt:               attempt.Number,
		SmtpStatusCode:        uint32(max(delivery.SMTPCode, 0)), // #nosec G115 -- SMTP reply codes are 3-digit
		EnhancedStatusCode:    delivery.EnhancedCode,
		Diagnostic:            truncate(delivery.Message, maxDiagnosticBytes),
		RemoteHost:            delivery.RemoteHost,
		Tls:                   delivery.TLS,
		AgentId:               attempt.AgentID,
		PoolId:                attempt.PoolID,
		SourceIp:              attempt.SourceIP,
		RenderedSha256:        attempt.RenderedSHA256,
		InboundFailureContext: task.GetInboundFailureContext(),
	}
	if len(delivery.Attempts) > 0 || delivery.Reason != "" {
		outcome.Reason = string(DominantReason(delivery))
	}
	return outcome
}

// ResultOf maps the delivery core's status to an outcome result.
func ResultOf(status DeliveryStatus) events.DeliveryResult {
	switch status {
	case DeliveryStatusDelivered:
		return events.DeliveryResult_DELIVERY_RESULT_DELIVERED
	case DeliveryStatusFailed:
		return events.DeliveryResult_DELIVERY_RESULT_FAILED
	default:
		return events.DeliveryResult_DELIVERY_RESULT_DEFERRED
	}
}

func firstRecipient(task *events.SmtpEgressTask) string {
	recipients := task.GetPayload().GetEnvelope().GetRcptTo()
	if len(recipients) == 0 {
		return ""
	}
	return recipients[0].GetAddress()
}

func truncate(value string, limit int) string {
	value = strings.TrimSpace(value)
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}
