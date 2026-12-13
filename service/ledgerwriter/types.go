// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ledgerwriter

import (
	"fmt"
	"math"
	"strings"
	"time"

	"uuid"

	ledger "corbie.sh/api/proto/gen/corbie/v1"
)

const (
	hashBytes     = 32
	schemaVersion = 2
)

type mailEventRow struct {
	EventID             uuid.UUID
	OccurredAt          time.Time
	TaskOriginatedAt    *time.Time
	SchemaVersion       uint32
	EventType           string
	SourceService       string
	TenantID            uuid.UUID
	ListenerID          uuid.UUID
	Direction           string
	StreamType          string
	DeliveryChannel     string
	TaskClass           string
	MessageRef          string
	TaskID              uuid.UUID
	SenderDomain        string
	RecipientDomain     string
	SenderHMACSHA256    string
	RecipientHMACSHA256 string
	MailboxHMACKeyID    string
	AcceptedEMLSHA256   string
	RenderedEMLSHA256   string
	BodySHA256          string
	SizeBytes           uint64
	UsageMetric         string
	UsageUnits          uint64
	SMTPStatusCode      uint16
	EnhancedStatusCode  string
	Attempt             uint64
	StatusCode          uint32
	FeedbackSignalType  string
	SuppressionScope    string
	SuppressionReason   string
	SuppressionCount    uint64
}

func mapMailEvent(event *ledger.MailEvent) (mailEventRow, error) {
	if event == nil {
		return mailEventRow{}, fmt.Errorf("mail event is nil")
	}

	eventID, err := parseRequiredUUID(event.GetEventId(), "event_id")
	if err != nil {
		return mailEventRow{}, err
	}
	tenantID, err := parseRequiredUUID(event.GetTenantId(), "tenant_id")
	if err != nil {
		return mailEventRow{}, err
	}
	listenerID, err := parseOptionalUUID(event.GetListenerId(), "listener_id")
	if err != nil {
		return mailEventRow{}, err
	}
	taskID, err := parseOptionalUUID(event.GetTaskId(), "task_id")
	if err != nil {
		return mailEventRow{}, err
	}

	if event.GetOccurredAtUnixMs() <= 0 {
		return mailEventRow{}, fmt.Errorf("occurred_at_unix_ms must be positive")
	}
	if event.GetSchemaVersion() == 0 {
		return mailEventRow{}, fmt.Errorf("schema_version must be positive")
	}
	if event.GetEventType() == ledger.MailEventType_MAIL_EVENT_TYPE_UNSPECIFIED {
		return mailEventRow{}, fmt.Errorf("event_type must be specified")
	}
	sourceService := strings.TrimSpace(event.GetSourceService())
	if sourceService == "" {
		return mailEventRow{}, fmt.Errorf("source_service must not be empty")
	}
	if event.GetDirection() == ledger.MailDirection_MAIL_DIRECTION_UNSPECIFIED {
		return mailEventRow{}, fmt.Errorf("direction must be specified")
	}
	if event.GetStreamType() == ledger.MailStreamType_MAIL_STREAM_TYPE_UNSPECIFIED {
		return mailEventRow{}, fmt.Errorf("stream_type must be specified")
	}
	if event.GetDeliveryChannel() == ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_UNSPECIFIED &&
		isEgressEvent(event.GetEventType()) {
		return mailEventRow{}, fmt.Errorf("delivery_channel must be specified for egress events")
	}
	var taskOriginatedAt *time.Time
	if event.GetTaskOriginatedAtUnixMs() < 0 {
		return mailEventRow{}, fmt.Errorf("task_originated_at_unix_ms must not be negative")
	}
	if event.GetTaskOriginatedAtUnixMs() > 0 {
		originatedAt := time.UnixMilli(event.GetTaskOriginatedAtUnixMs()).UTC()
		taskOriginatedAt = &originatedAt
	}
	if event.GetSchemaVersion() >= schemaVersion && isEgressEvent(event.GetEventType()) {
		if taskOriginatedAt == nil {
			return mailEventRow{}, fmt.Errorf("task_originated_at_unix_ms must be positive for schema version %d egress events", event.GetSchemaVersion())
		}
		if event.GetTaskClass() == ledger.MailTaskClass_MAIL_TASK_CLASS_UNSPECIFIED {
			return mailEventRow{}, fmt.Errorf("task_class must be specified for schema version %d egress events", event.GetSchemaVersion())
		}
	}
	taskClass := ""
	if event.GetTaskClass() != ledger.MailTaskClass_MAIL_TASK_CLASS_UNSPECIFIED {
		taskClass = event.GetTaskClass().String()
	}
	if event.GetSmtpStatusCode() > 999 {
		return mailEventRow{}, fmt.Errorf("smtp_status_code must be less than 1000")
	}

	senderHMAC, err := optionalBinaryString(event.GetSenderHmacSha256(), "sender_hmac_sha256")
	if err != nil {
		return mailEventRow{}, err
	}
	recipientHMAC, err := optionalBinaryString(event.GetRecipientHmacSha256(), "recipient_hmac_sha256")
	if err != nil {
		return mailEventRow{}, err
	}
	acceptedHash, err := optionalBinaryString(event.GetAcceptedEmlSha256(), "accepted_eml_sha256")
	if err != nil {
		return mailEventRow{}, err
	}
	renderedHash, err := optionalBinaryString(event.GetRenderedEmlSha256(), "rendered_eml_sha256")
	if err != nil {
		return mailEventRow{}, err
	}
	bodyHash, err := optionalBinaryString(event.GetBodySha256(), "body_sha256")
	if err != nil {
		return mailEventRow{}, err
	}
	mailboxHMACKeyID := strings.TrimSpace(event.GetMailboxHmacKeyId())
	if (senderHMAC != "" || recipientHMAC != "") && mailboxHMACKeyID == "" {
		return mailEventRow{}, fmt.Errorf("mailbox_hmac_key_id must not be empty when mailbox HMACs are set")
	}

	smtpStatusCode := event.GetSmtpStatusCode()
	if smtpStatusCode > math.MaxUint16 {
		return mailEventRow{}, fmt.Errorf("smtp_status_code %d is out of range", smtpStatusCode)
	}

	return mailEventRow{
		EventID:             eventID,
		OccurredAt:          time.UnixMilli(event.GetOccurredAtUnixMs()).UTC(),
		TaskOriginatedAt:    taskOriginatedAt,
		SchemaVersion:       event.GetSchemaVersion(),
		EventType:           event.GetEventType().String(),
		SourceService:       sourceService,
		TenantID:            tenantID,
		ListenerID:          listenerID,
		Direction:           event.GetDirection().String(),
		StreamType:          event.GetStreamType().String(),
		DeliveryChannel:     event.GetDeliveryChannel().String(),
		TaskClass:           taskClass,
		MessageRef:          strings.TrimSpace(event.GetMessageRef()),
		TaskID:              taskID,
		SenderDomain:        strings.ToLower(strings.TrimSpace(event.GetSenderDomain())),
		RecipientDomain:     strings.ToLower(strings.TrimSpace(event.GetRecipientDomain())),
		SenderHMACSHA256:    senderHMAC,
		RecipientHMACSHA256: recipientHMAC,
		MailboxHMACKeyID:    mailboxHMACKeyID,
		AcceptedEMLSHA256:   acceptedHash,
		RenderedEMLSHA256:   renderedHash,
		BodySHA256:          bodyHash,
		SizeBytes:           event.GetSizeBytes(),
		UsageMetric:         strings.TrimSpace(event.GetUsageMetric()),
		UsageUnits:          event.GetUsageUnits(),
		SMTPStatusCode:      uint16(smtpStatusCode),
		EnhancedStatusCode:  strings.TrimSpace(event.GetEnhancedStatusCode()),
		Attempt:             event.GetAttempt(),
		StatusCode:          event.GetStatusCode(),
		FeedbackSignalType:  strings.TrimSpace(event.GetFeedbackSignalType()),
		SuppressionScope:    strings.TrimSpace(event.GetSuppressionScope()),
		SuppressionReason:   strings.TrimSpace(event.GetSuppressionReason()),
		SuppressionCount:    event.GetSuppressionFeedbackCount(),
	}, nil
}

func isEgressEvent(eventType ledger.MailEventType) bool {
	switch eventType {
	case ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_TASK_CREATED,
		ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_ATTEMPTED,
		ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED,
		ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED,
		ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_DEFERRED,
		ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED,
		ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED:
		return true
	default:
		return false
	}
}

func parseRequiredUUID(raw, field string) (uuid.UUID, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return uuid.Nil(), fmt.Errorf("%s must not be empty", field)
	}
	parsed, err := uuid.Parse(trimmed)
	if err != nil {
		return uuid.Nil(), fmt.Errorf("%s must be a valid UUID: %w", field, err)
	}
	return parsed, nil
}

func parseOptionalUUID(raw, field string) (uuid.UUID, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return uuid.Nil(), nil
	}
	parsed, err := uuid.Parse(trimmed)
	if err != nil {
		return uuid.Nil(), fmt.Errorf("%s must be a valid UUID: %w", field, err)
	}
	return parsed, nil
}

func optionalBinaryString(value []byte, field string) (string, error) {
	if len(value) == 0 {
		return "", nil
	}
	if len(value) != hashBytes {
		return "", fmt.Errorf("%s must be %d bytes when set", field, hashBytes)
	}
	return string(value), nil
}
