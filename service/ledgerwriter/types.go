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
	// TraceID is the sampled trace that published the event, or empty.
	TraceID string
}

func mapMailEvent(event *ledger.MailEvent) (mailEventRow, error) {
	if event == nil {
		return mailEventRow{}, fmt.Errorf("mail event is nil")
	}
	row := mailEventRow{
		OccurredAt:         time.UnixMilli(event.GetOccurredAtUnixMs()).UTC(),
		SchemaVersion:      event.GetSchemaVersion(),
		EventType:          event.GetEventType().String(),
		Direction:          event.GetDirection().String(),
		StreamType:         event.GetStreamType().String(),
		DeliveryChannel:    event.GetDeliveryChannel().String(),
		MessageRef:         strings.TrimSpace(event.GetMessageRef()),
		SenderDomain:       strings.ToLower(strings.TrimSpace(event.GetSenderDomain())),
		RecipientDomain:    strings.ToLower(strings.TrimSpace(event.GetRecipientDomain())),
		SizeBytes:          event.GetSizeBytes(),
		UsageMetric:        strings.TrimSpace(event.GetUsageMetric()),
		UsageUnits:         event.GetUsageUnits(),
		EnhancedStatusCode: strings.TrimSpace(event.GetEnhancedStatusCode()),
		Attempt:            event.GetAttempt(),
		StatusCode:         event.GetStatusCode(),
		FeedbackSignalType: strings.TrimSpace(event.GetFeedbackSignalType()),
		SuppressionScope:   strings.TrimSpace(event.GetSuppressionScope()),
		SuppressionReason:  strings.TrimSpace(event.GetSuppressionReason()),
		SuppressionCount:   event.GetSuppressionFeedbackCount(),
	}
	// In this order, so an event with several faults reports the first.
	steps := []func(*ledger.MailEvent, *mailEventRow) error{
		mapEventIDs, checkEventKind, mapTaskOrigin, mapSMTPStatus, mapDigests,
	}
	for _, step := range steps {
		if err := step(event, &row); err != nil {
			return mailEventRow{}, err
		}
	}
	return row, nil
}

// mapEventIDs parses the event's identifiers into row.
func mapEventIDs(event *ledger.MailEvent, row *mailEventRow) error {
	var err error
	if row.EventID, err = parseRequiredUUID(event.GetEventId(), "event_id"); err != nil {
		return err
	}
	if row.TenantID, err = parseRequiredUUID(event.GetTenantId(), "tenant_id"); err != nil {
		return err
	}
	if row.ListenerID, err = parseOptionalUUID(event.GetListenerId(), "listener_id"); err != nil {
		return err
	}
	row.TaskID, err = parseOptionalUUID(event.GetTaskId(), "task_id")
	return err
}

// checkEventKind checks the fields that say what the event is, and sets row's source service.
func checkEventKind(event *ledger.MailEvent, row *mailEventRow) error {
	if event.GetOccurredAtUnixMs() <= 0 {
		return fmt.Errorf("occurred_at_unix_ms must be positive")
	}
	if event.GetSchemaVersion() == 0 {
		return fmt.Errorf("schema_version must be positive")
	}
	if event.GetEventType() == ledger.MailEventType_MAIL_EVENT_TYPE_UNSPECIFIED {
		return fmt.Errorf("event_type must be specified")
	}
	row.SourceService = strings.TrimSpace(event.GetSourceService())
	if row.SourceService == "" {
		return fmt.Errorf("source_service must not be empty")
	}
	if event.GetDirection() == ledger.MailDirection_MAIL_DIRECTION_UNSPECIFIED {
		return fmt.Errorf("direction must be specified")
	}
	if event.GetStreamType() == ledger.MailStreamType_MAIL_STREAM_TYPE_UNSPECIFIED {
		return fmt.Errorf("stream_type must be specified")
	}
	if event.GetDeliveryChannel() == ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_UNSPECIFIED &&
		isEgressEvent(event.GetEventType()) {
		return fmt.Errorf("delivery_channel must be specified for egress events")
	}
	return nil
}

// mapTaskOrigin sets row's task origin time and class, which egress events of the current schema
// must carry.
func mapTaskOrigin(event *ledger.MailEvent, row *mailEventRow) error {
	if event.GetTaskOriginatedAtUnixMs() < 0 {
		return fmt.Errorf("task_originated_at_unix_ms must not be negative")
	}
	if event.GetTaskOriginatedAtUnixMs() > 0 {
		originatedAt := time.UnixMilli(event.GetTaskOriginatedAtUnixMs()).UTC()
		row.TaskOriginatedAt = &originatedAt
	}
	if event.GetSchemaVersion() >= schemaVersion && isEgressEvent(event.GetEventType()) {
		if row.TaskOriginatedAt == nil {
			return fmt.Errorf("task_originated_at_unix_ms must be positive for schema version %d egress events", event.GetSchemaVersion())
		}
		if event.GetTaskClass() == ledger.MailTaskClass_MAIL_TASK_CLASS_UNSPECIFIED {
			return fmt.Errorf("task_class must be specified for schema version %d egress events", event.GetSchemaVersion())
		}
	}
	if event.GetTaskClass() != ledger.MailTaskClass_MAIL_TASK_CLASS_UNSPECIFIED {
		row.TaskClass = event.GetTaskClass().String()
	}
	return nil
}

// mapSMTPStatus sets row's SMTP status code, which has at most three digits.
func mapSMTPStatus(event *ledger.MailEvent, row *mailEventRow) error {
	smtpStatusCode := event.GetSmtpStatusCode()
	if smtpStatusCode > 999 {
		return fmt.Errorf("smtp_status_code must be less than 1000")
	}
	if smtpStatusCode > math.MaxUint16 {
		return fmt.Errorf("smtp_status_code %d is out of range", smtpStatusCode)
	}
	row.SMTPStatusCode = uint16(smtpStatusCode)
	return nil
}

// mapDigests decodes row's mailbox HMACs and content hashes; HMACs need the key that made them.
func mapDigests(event *ledger.MailEvent, row *mailEventRow) error {
	digests := []struct {
		value []byte
		field string
		dst   *string
	}{
		{event.GetSenderHmacSha256(), "sender_hmac_sha256", &row.SenderHMACSHA256},
		{event.GetRecipientHmacSha256(), "recipient_hmac_sha256", &row.RecipientHMACSHA256},
		{event.GetAcceptedEmlSha256(), "accepted_eml_sha256", &row.AcceptedEMLSHA256},
		{event.GetRenderedEmlSha256(), "rendered_eml_sha256", &row.RenderedEMLSHA256},
		{event.GetBodySha256(), "body_sha256", &row.BodySHA256},
	}
	for _, d := range digests {
		decoded, err := optionalBinaryString(d.value, d.field)
		if err != nil {
			return err
		}
		*d.dst = decoded
	}
	row.MailboxHMACKeyID = strings.TrimSpace(event.GetMailboxHmacKeyId())
	if (row.SenderHMACSHA256 != "" || row.RecipientHMACSHA256 != "") && row.MailboxHMACKeyID == "" {
		return fmt.Errorf("mailbox_hmac_key_id must not be empty when mailbox HMACs are set")
	}
	return nil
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
