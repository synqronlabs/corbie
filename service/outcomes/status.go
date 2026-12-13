// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package outcomes

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/ledger"
	mailnotify "corbie.sh/notify"
	"corbie.sh/telemetry"
)

// Status is an attempt's status in client notifications and the ledger.
type Status string

// The statuses an outcome reports.
const (
	StatusAttempted  Status = "attempted"
	StatusDelivered  Status = "delivered"
	StatusDeferred   Status = "deferred"
	StatusFailed     Status = "failed"
	StatusExpired    Status = "expired"
	StatusSuppressed Status = "suppressed"
)

// The ledger's suppression scope and reasons for an outcome the sender did not send. A hold's
// reasons name the hold, as the accept path records them.
const (
	suppressionScopeGlobal = "global"
	suppressionScopeTenant = "tenant"
	holdReasonAccess       = "access_hold"
	holdReasonOutbound     = "outbound_hold"
)

// statusesOf returns the statuses an outcome reports, in order: attempted first when the sender
// started delivery, then the result.
func statusesOf(outcome *events.DeliveryOutcome) []Status {
	result := resultStatus(outcome.GetResult())
	if outcome.GetAttempted() {
		return []Status{StatusAttempted, result}
	}
	return []Status{result}
}

func resultStatus(result events.DeliveryResult) Status {
	switch result {
	case events.DeliveryResult_DELIVERY_RESULT_DELIVERED:
		return StatusDelivered
	case events.DeliveryResult_DELIVERY_RESULT_DEFERRED:
		return StatusDeferred
	case events.DeliveryResult_DELIVERY_RESULT_EXPIRED:
		return StatusExpired
	case events.DeliveryResult_DELIVERY_RESULT_SUPPRESSED:
		return StatusSuppressed
	default:
		return StatusFailed
	}
}

// publishLedger publishes the ledger event of one of the outcome's statuses, retrying until it is
// stored or ctx ends.
func (s *Service) publishLedger(ctx context.Context, outcome *events.DeliveryOutcome, status Status, keepAlive func() error) error {
	input := ledger.ExecutionInput{
		Channel:       events.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		EventType:     ledger.EventTypeForOutcome(string(status)),
		SourceService: ledger.SourceSMTPEgress,
		Task:          outcome,
		Attempt:       uint64(outcome.GetAttempt()),
		OccurredAt:    time.UnixMilli(outcome.GetOccurredAtUnixMs()).UTC(),
	}
	if status != StatusAttempted {
		input.SMTPStatusCode = outcome.GetSmtpStatusCode()
		input.EnhancedStatusCode = outcome.GetEnhancedStatusCode()
	}
	if status == StatusSuppressed {
		input.SuppressionScope, input.SuppressionReason = suppressionOf(outcome)
		input.SuppressionFeedbackCount = outcome.GetSuppressionFeedbackCount()
	}
	event, err := ledger.ExecutionEvent(input)
	if err != nil {
		// An event that cannot be built never will be; retrying the outcome would not help.
		s.logger.ErrorContext(ctx, "outcomes cannot build ledger event", "task_id", outcome.GetMetadata().GetTaskId(), "status", status, "err", err)
		return nil
	}
	if err := ledger.PublishRequired(ctx, s.ledger, event, keepAlive); err != nil {
		return fmt.Errorf("outcomes: publish %s ledger event: %w", status, err)
	}
	return nil
}

// suppressionOf returns the ledger's scope and reason for a suppressed outcome. A list suppression's
// reason is the one stored with it, which the sender reports as the diagnostic.
func suppressionOf(outcome *events.DeliveryOutcome) (scope, reason string) {
	switch outcome.GetSuppressionCause() {
	case events.SuppressionCause_SUPPRESSION_CAUSE_GLOBAL_LIST:
		return suppressionScopeGlobal, outcome.GetDiagnostic()
	case events.SuppressionCause_SUPPRESSION_CAUSE_ACCESS_HOLD:
		return suppressionScopeTenant, holdReasonAccess
	case events.SuppressionCause_SUPPRESSION_CAUSE_OUTBOUND_HOLD:
		return suppressionScopeTenant, holdReasonOutbound
	default:
		return suppressionScopeTenant, outcome.GetDiagnostic()
	}
}

// StatusEvent is the client notification body for one status of an attempt. Channel and
// CorrelationID join it to its worker and to the message's accepted event, and MessageRef
// identifies the message itself.
type StatusEvent struct {
	Channel            string `json:"channel"`
	TaskID             string `json:"task_id"`
	TenantID           string `json:"tenant_id"`
	ListenerID         string `json:"listener_id"`
	MessageRef         string `json:"message_ref,omitempty"`
	CorrelationID      string `json:"correlation_id,omitempty"`
	Status             Status `json:"status"`
	Attempt            uint64 `json:"attempt"`
	AcceptedAtUTC      int64  `json:"accepted_at_utc"`
	OccurredAtUTC      int64  `json:"occurred_at_utc"`
	SourceIP           string `json:"source_ip,omitempty"`
	DestinationDomain  string `json:"destination_domain,omitempty"`
	RemoteHost         string `json:"remote_host,omitempty"`
	SMTPCode           int    `json:"smtp_code,omitempty"`
	EnhancedStatusCode string `json:"enhanced_status_code,omitempty"`
	Reason             string `json:"reason,omitempty"`
	RemoteResponse     string `json:"remote_response,omitempty"`
	NextRetryAtUTC     int64  `json:"next_retry_at_utc,omitempty"`
	CorrelationTaskID  string `json:"correlation_task_id,omitempty"`
}

// statusEvent returns the notification body for one of the outcome's statuses. The attempted status
// says only where the attempt was sent from; the result carries the remote server's reply.
func statusEvent(outcome *events.DeliveryOutcome, status Status) StatusEvent {
	metadata := outcome.GetMetadata()
	event := StatusEvent{
		Channel:           mailnotify.ChannelSMTP,
		TaskID:            metadata.GetTaskId(),
		TenantID:          metadata.GetTenantId(),
		ListenerID:        metadata.GetListenerId(),
		MessageRef:        metadata.GetMessageRef(),
		CorrelationID:     metadata.GetAcceptedTaskId(),
		Status:            status,
		Attempt:           uint64(outcome.GetAttempt()),
		AcceptedAtUTC:     metadata.GetAcceptedAtUtc(),
		OccurredAtUTC:     time.UnixMilli(outcome.GetOccurredAtUnixMs()).UTC().Unix(),
		SourceIP:          outcome.GetSourceIp(),
		DestinationDomain: recipientDomain(outcome.GetRecipient()),
		CorrelationTaskID: metadata.GetCorrelationTaskId(),
	}
	if status == StatusAttempted {
		return event
	}
	event.RemoteHost = outcome.GetRemoteHost()
	event.SMTPCode = int(outcome.GetSmtpStatusCode())
	event.EnhancedStatusCode = outcome.GetEnhancedStatusCode()
	event.Reason = statusReason(outcome, status)
	event.RemoteResponse = outcome.GetDiagnostic()
	if next := outcome.GetNextAttemptAtUnixMs(); status == StatusDeferred && next > 0 {
		event.NextRetryAtUTC = time.UnixMilli(next).UTC().Unix()
	}
	return event
}

// statusReason is the outcome's reason, or the status's own when the sender gave none.
func statusReason(outcome *events.DeliveryOutcome, status Status) string {
	if reason := outcome.GetReason(); reason != "" {
		return reason
	}
	switch status {
	case StatusDelivered:
		return "delivered"
	case StatusExpired:
		return "task_expired"
	case StatusSuppressed:
		return "recipient_suppressed"
	case StatusFailed:
		return "delivery_failed"
	default:
		return "delivery_deferred"
	}
}

func recipientDomain(address string) string {
	at := strings.LastIndexByte(address, '@')
	if at < 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(address[at+1:], "."))
}

// notify publishes the client notification of one of the outcome's statuses. A notification is
// best effort: a failure is logged, and the outcome is not retried for it.
func (s *Service) notify(ctx context.Context, outcome *events.DeliveryOutcome, status Status) {
	if s.notifications == nil {
		return
	}
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	metadata := outcome.GetMetadata()
	payload, err := json.Marshal(statusEvent(outcome, status))
	if err != nil {
		logger.DebugContext(ctx, "outcomes status payload marshal failed", "task_id", metadata.GetTaskId(), "status", status, "err", err)
		return
	}
	attempt := mailnotify.Attempt{
		TenantID: metadata.GetTenantId(), ListenerID: metadata.GetListenerId(), TaskID: metadata.GetTaskId(),
		Number: uint64(outcome.GetAttempt()), Status: string(status),
	}
	if err := s.notifications.PublishAttempt(ctx, attempt, payload); err != nil {
		logger.WarnContext(ctx, "outcomes client notification publish failed", "task_id", metadata.GetTaskId(), "status", status, "err", err)
	}
}
