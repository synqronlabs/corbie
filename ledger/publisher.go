// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package ledger builds and publishes MailEvent ledger facts.
package ledger

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"uuid"

	"google.golang.org/protobuf/proto"

	"corbie.sh/uuidutil"

	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
)

// Ledger event schema version and source-service identifiers attached to
// published mail events. Sources are observability metadata only.
const (
	SchemaVersion = 2

	SourceSMTPSubmission = "smtp-submission"
	SourceSMTPMTA        = "smtp-mta"
	SourceSMTPEgress     = "smtp-egress"
	SourceS3Egress       = "s3-egress"
)

// MetricRspamdScanUnit is the usage metric for one message that a listener
// chose to scan. The value is recorded usage history, so it never changes.
const MetricRspamdScanUnit = "rspamd.scan_unit"

var eventIDNamespace = uuid.MustParse("3402694b-20ce-5ac0-9358-6d8288eb8f0d")

// Publisher is the outbound mail-ledger publish boundary. Implementations
// must deliver events durably; batching and retry stay with the caller.
type Publisher interface {
	Publish(context.Context, string, proto.Message, ...messaging.PublishOption) error
}

// StreamVerifier checks that the ledger stream and subject exist before
// publishing. A nil verifier skips verification.
type StreamVerifier interface {
	VerifyStream(context.Context, string, ...string) error
}

// EgressTask is the minimum egress-task surface needed for ledger facts:
// durable metadata plus payload for origin and outcome derivation.
type EgressTask interface {
	proto.Message
	GetMetadata() *corbiev1.EgressMetadata
	GetPayload() *corbiev1.Payload
}

// ExecutionInput carries one delivery-attempt outcome for execution-event
// publishing: channel, outcome, attempt, SMTP evidence, and suppression
// context when the attempt was suppressed.
type ExecutionInput struct {
	Channel                  corbiev1.MailDeliveryChannel
	EventType                corbiev1.MailEventType
	SourceService            string
	Task                     EgressTask
	Attempt                  uint64
	StatusCode               uint32
	SMTPStatusCode           uint32
	EnhancedStatusCode       string
	SuppressionScope         string
	SuppressionReason        string
	SuppressionFeedbackCount uint64
	OccurredAt               time.Time
	// RenderedEMLSHA256 is the SHA-256 of the bytes the attempt sent, as the
	// edge agent reported it. Empty when the attempt sent nothing.
	RenderedEMLSHA256 []byte
}

// AcceptanceInput carries one accepted-message fact for acceptance-event
// publishing: tenant, listener, direction, stream, and size metadata.
// AcceptedEMLSHA256 carries the SHA-256 of the message representation clients
// can retrieve when the producer has it, including receiver-added headers, so
// downstream hash-evidence lookups match exactly.
type AcceptanceInput struct {
	EventType         corbiev1.MailEventType
	SourceService     string
	TenantID          string
	ListenerID        string
	Direction         corbiev1.MailDirection
	StreamType        corbiev1.MailStreamType
	TransactionRef    string
	Sender            string
	SizeBytes         uint64
	OccurredAt        time.Time
	AcceptedEMLSHA256 []byte
	// RspamdScanUnits is 1 when the listener's message was scanned under the
	// tenant's entitlement; usage history sums it as rspamd.scan_unit.
	RspamdScanUnits uint64
}

// VerifyStream ensures the ledger stream and wildcard subject exist. A nil
// verifier is a no-op returning nil so callers can disable verification.
func VerifyStream(ctx context.Context, verifier StreamVerifier) error {
	if verifier == nil {
		return nil
	}
	return verifier.VerifyStream(ctx, config.DefaultLedgerWriterStreamName, config.DefaultLedgerWriterSubjectWildcard)
}

// PublishTaskCreated builds and publishes the task-created ledger fact for one
// egress task. It derives origin time and identity from the task itself.
func PublishTaskCreated(ctx context.Context, pub Publisher, channel corbiev1.MailDeliveryChannel, sourceService string, task EgressTask, messageRef string) error {
	originatedAt, err := TaskOriginatedAt(task)
	if err != nil {
		return err
	}
	event, err := TaskCreatedEvent(channel, sourceService, task, messageRef, originatedAt)
	if err != nil {
		return err
	}
	return publish(ctx, pub, event)
}

// PublishSuppressedTaskCreated publishes the task-created fact for a task the
// accept path suppressed before it was queued. It records no usage, because the
// task was never deliverable and must not count as outbound usage.
func PublishSuppressedTaskCreated(ctx context.Context, pub Publisher, channel corbiev1.MailDeliveryChannel, sourceService string, task EgressTask, messageRef string) error {
	originatedAt, err := TaskOriginatedAt(task)
	if err != nil {
		return err
	}
	event, err := SuppressedTaskCreatedEvent(channel, sourceService, task, messageRef, originatedAt)
	if err != nil {
		return err
	}
	return publish(ctx, pub, event)
}

// SuppressedTaskCreatedEvent builds the task-created fact for a task suppressed
// at acceptance. The task is visible to analytics but carries no usage units.
func SuppressedTaskCreatedEvent(channel corbiev1.MailDeliveryChannel, sourceService string, task EgressTask, messageRef string, now time.Time) (*corbiev1.MailEvent, error) {
	event, err := TaskCreatedEvent(channel, sourceService, task, messageRef, now)
	if err != nil {
		return nil, err
	}
	event.UsageMetric = ""
	event.UsageUnits = 0
	return event, nil
}

// PublishAcceptanceBatchRequired retries one prebuilt acceptance batch until
// JetStream confirms it or the SMTP transaction context is canceled.
func PublishAcceptanceBatchRequired(ctx context.Context, pub Publisher, batchID string, inputs []AcceptanceInput) error {
	if pub == nil {
		return fmt.Errorf("mail ledger publisher is nil")
	}
	batch, err := AcceptanceBatch(batchID, inputs)
	if err != nil {
		return err
	}
	var publishErr error
	for {
		publishErr = pub.Publish(ctx, config.DefaultLedgerWriterBatchSubject, batch, messaging.WithMessageID(batch.GetBatchId()))
		// The batch identity is stable per transaction, so a conflict means the
		// identical acceptance batch is already being stored.
		if publishErr == nil || messaging.IsDuplicateMessageConflict(publishErr) {
			return nil
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return fmt.Errorf("publish required mail ledger acceptance batch: %w: %w", publishErr, ctx.Err())
		case <-timer.C:
		}
	}
}

// AcceptanceBatch builds one prebuilt acceptance batch for durable publish.
// It validates batch identity and inputs without publishing.
func AcceptanceBatch(batchID string, inputs []AcceptanceInput) (*corbiev1.MailEventBatch, error) {
	batchUUID, err := uuid.Parse(strings.TrimSpace(batchID))
	if err != nil {
		return nil, fmt.Errorf("parse mail ledger batch id: %w", err)
	}
	if len(inputs) == 0 {
		return nil, fmt.Errorf("mail ledger acceptance batch is empty")
	}
	events := make([]*corbiev1.MailEvent, 0, len(inputs))
	for index, input := range inputs {
		event, err := AcceptanceEvent(input)
		if err != nil {
			return nil, fmt.Errorf("build acceptance event %d: %w", index, err)
		}
		events = append(events, event)
	}
	return &corbiev1.MailEventBatch{BatchId: batchUUID.String(), Events: events}, nil
}

// AcceptanceEvent builds the ledger fact for one accepted message, deriving
// event identity and timestamps from the input.
func AcceptanceEvent(input AcceptanceInput) (*corbiev1.MailEvent, error) {
	switch input.EventType {
	case corbiev1.MailEventType_MAIL_EVENT_TYPE_MESSAGE_SUBMISSION_ACCEPTED,
		corbiev1.MailEventType_MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED:
	default:
		return nil, fmt.Errorf("mail ledger acceptance event type %s is invalid", input.EventType)
	}
	if _, err := uuid.Parse(strings.TrimSpace(input.TransactionRef)); err != nil {
		return nil, fmt.Errorf("parse mail ledger transaction reference: %w", err)
	}
	if _, err := uuid.Parse(strings.TrimSpace(input.TenantID)); err != nil {
		return nil, fmt.Errorf("parse mail ledger acceptance tenant id: %w", err)
	}
	if _, err := uuid.Parse(strings.TrimSpace(input.ListenerID)); err != nil {
		return nil, fmt.Errorf("parse mail ledger acceptance listener id: %w", err)
	}
	if strings.TrimSpace(input.SourceService) == "" {
		return nil, fmt.Errorf("mail ledger acceptance source service is empty")
	}
	direction := mapDirection(input.Direction)
	if direction == corbiev1.MailDirection_MAIL_DIRECTION_UNSPECIFIED {
		return nil, fmt.Errorf("mail ledger acceptance direction is unspecified")
	}
	streamType := mapStreamType(input.StreamType)
	if streamType == corbiev1.MailStreamType_MAIL_STREAM_TYPE_UNSPECIFIED {
		return nil, fmt.Errorf("mail ledger acceptance stream type is unspecified")
	}
	if input.OccurredAt.IsZero() {
		return nil, fmt.Errorf("mail ledger acceptance time is zero")
	}
	acceptedHash, err := optionalHash(input.AcceptedEMLSHA256, "accepted_eml_sha256")
	if err != nil {
		return nil, err
	}
	eventID := deterministicUUID(
		"acceptance",
		input.EventType.String(),
		input.TransactionRef,
		input.TenantID,
		input.ListenerID,
		streamType.String(),
	)
	event := &corbiev1.MailEvent{
		AcceptedEmlSha256: acceptedHash,
		EventId:           eventID.String(),
		OccurredAtUnixMs:  input.OccurredAt.UTC().UnixMilli(),
		SchemaVersion:     SchemaVersion,
		EventType:         input.EventType,
		SourceService:     strings.TrimSpace(input.SourceService),
		TenantId:          strings.TrimSpace(input.TenantID),
		ListenerId:        strings.TrimSpace(input.ListenerID),
		Direction:         direction,
		StreamType:        streamType,
		MessageRef:        strings.TrimSpace(input.TransactionRef),
		SenderDomain:      mailboxDomain(input.Sender),
		SizeBytes:         input.SizeBytes,
	}
	if input.RspamdScanUnits > 0 {
		event.UsageMetric = MetricRspamdScanUnit
		event.UsageUnits = input.RspamdScanUnits
	}
	return event, nil
}

// PublishEvent publishes a prebuilt ledger event using its stable event ID as
// the JetStream deduplication key.
func PublishEvent(ctx context.Context, pub Publisher, event *corbiev1.MailEvent) error {
	return publish(ctx, pub, event)
}

// PublishRequired retries one prebuilt event without changing its identity or
// timestamp. keepAlive must extend the caller's ownership of the source work.
func PublishRequired(ctx context.Context, pub Publisher, event *corbiev1.MailEvent, keepAlive func() error) error {
	var publishErr error
	for {
		publishErr = PublishEvent(ctx, pub, event)
		if publishErr == nil {
			return nil
		}
		if keepAlive != nil {
			if err := keepAlive(); err != nil {
				return fmt.Errorf("publish required mail ledger event: %w; extend source ownership: %w", publishErr, err)
			}
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return fmt.Errorf("publish required mail ledger event: %w: %w", publishErr, ctx.Err())
		case <-timer.C:
		}
	}
}

// ForwardingDSN is a delivery status notification received for a forwarded message: the task it
// answers, the forward recipient's domain, its signal and status, the fingerprint that makes the
// event's identity, and whether it was relayed to the sender or suppressed.
type ForwardingDSN struct {
	TenantID, ListenerID, TaskID, MessageRef string
	RecipientDomain, SignalType              string
	SMTPStatus                               uint32
	EnhancedStatus                           string
	Fingerprint                              []byte
	Relayed                                  bool
}

// ForwardingDSNReceivedEvent builds an idempotent ledger fact correlated to the
// original forwarding task rather than the generated SRS return task.
func ForwardingDSNReceivedEvent(dsn ForwardingDSN, now time.Time) (*corbiev1.MailEvent, error) {
	tenantID, listenerID, taskID := dsn.TenantID, dsn.ListenerID, dsn.TaskID
	if _, err := uuid.Parse(strings.TrimSpace(tenantID)); err != nil {
		return nil, fmt.Errorf("parse forwarding DSN tenant id: %w", err)
	}
	if _, err := uuid.Parse(strings.TrimSpace(listenerID)); err != nil {
		return nil, fmt.Errorf("parse forwarding DSN listener id: %w", err)
	}
	if _, err := uuid.Parse(strings.TrimSpace(taskID)); err != nil {
		return nil, fmt.Errorf("parse forwarding DSN task id: %w", err)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	eventID := deterministicUUID("forwarding-dsn", taskID, fmt.Sprintf("%x", dsn.Fingerprint))
	eventType := corbiev1.MailEventType_MAIL_EVENT_TYPE_FORWARDING_DSN_SUPPRESSED
	if dsn.Relayed {
		eventType = corbiev1.MailEventType_MAIL_EVENT_TYPE_FEEDBACK_DSN_RECEIVED
	}
	return &corbiev1.MailEvent{
		EventId:            eventID.String(),
		OccurredAtUnixMs:   now.UTC().UnixMilli(),
		SchemaVersion:      SchemaVersion,
		EventType:          eventType,
		SourceService:      SourceSMTPMTA,
		TenantId:           strings.TrimSpace(tenantID),
		ListenerId:         strings.TrimSpace(listenerID),
		Direction:          corbiev1.MailDirection_MAIL_DIRECTION_INBOUND,
		StreamType:         corbiev1.MailStreamType_MAIL_STREAM_TYPE_SYSTEM,
		MessageRef:         strings.TrimSpace(dsn.MessageRef),
		TaskId:             strings.TrimSpace(taskID),
		RecipientDomain:    strings.ToLower(strings.TrimSpace(dsn.RecipientDomain)),
		SmtpStatusCode:     dsn.SMTPStatus,
		EnhancedStatusCode: strings.TrimSpace(dsn.EnhancedStatus),
		FeedbackSignalType: strings.TrimSpace(dsn.SignalType),
	}, nil
}

// TaskCreatedEvent builds the task-created ledger fact without publishing,
// deriving origin identity from the task and the supplied timestamp.
func TaskCreatedEvent(channel corbiev1.MailDeliveryChannel, sourceService string, task EgressTask, messageRef string, now time.Time) (*corbiev1.MailEvent, error) {
	event, err := baseEvent(corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_TASK_CREATED, channel, sourceService, task, 0, now)
	if err != nil {
		return nil, err
	}
	action := task.GetMetadata().GetRoutingDecision().GetTerminalAction()
	if action != corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN && action != corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_SRS_RETURN {
		event.UsageMetric = UsageMetric(channel)
		event.UsageUnits = 1
	}
	event.MessageRef = strings.TrimSpace(messageRef)
	if event.GetMessageRef() == "" {
		event.MessageRef = strings.TrimSpace(task.GetMetadata().GetMessageRef())
	}
	return event, nil
}

// TaskOriginatedAt returns the stable task-origin time carried by task
// metadata, preferring millisecond precision during rolling upgrades.
func TaskOriginatedAt(task EgressTask) (time.Time, error) {
	if task == nil || task.GetMetadata() == nil {
		return time.Time{}, fmt.Errorf("mail ledger task metadata is nil")
	}
	metadata := task.GetMetadata()
	if originatedAtMS := metadata.GetTaskOriginatedAtUnixMs(); originatedAtMS > 0 {
		return time.UnixMilli(originatedAtMS).UTC(), nil
	}
	if acceptedAt := metadata.GetAcceptedAtUtc(); acceptedAt > 0 {
		return time.Unix(acceptedAt, 0).UTC(), nil
	}
	return time.Time{}, fmt.Errorf("mail ledger task origin time is missing")
}

// TaskCreatedSource returns the service that originally created a task. Egress
// consumers use it when repairing a missing task-created fact so the replayed
// row is byte-for-byte compatible with the producer's logical event.
func TaskCreatedSource(task EgressTask) (string, error) {
	if task == nil || task.GetMetadata() == nil {
		return "", fmt.Errorf("mail ledger task metadata is nil")
	}
	metadata := task.GetMetadata()
	action := metadata.GetRoutingDecision().GetTerminalAction()
	if action == corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN {
		return SourceSMTPEgress, nil
	}
	switch metadata.GetMailDirection() {
	case corbiev1.MailDirection_MAIL_DIRECTION_OUTBOUND:
		return SourceSMTPSubmission, nil
	case corbiev1.MailDirection_MAIL_DIRECTION_INBOUND:
		return SourceSMTPMTA, nil
	default:
		return "", fmt.Errorf("mail ledger task direction is unspecified")
	}
}

// ExecutionEvent builds the execution ledger fact for one delivery attempt
// without publishing, normalizing outcome and SMTP evidence.
func ExecutionEvent(input ExecutionInput) (*corbiev1.MailEvent, error) {
	if input.Attempt == 0 {
		input.Attempt = 1
	}
	event, err := baseEvent(input.EventType, input.Channel, input.SourceService, input.Task, input.Attempt, input.OccurredAt)
	if err != nil {
		return nil, err
	}
	renderedHash, err := optionalHash(input.RenderedEMLSHA256, "rendered_eml_sha256")
	if err != nil {
		return nil, err
	}
	event.RenderedEmlSha256 = renderedHash
	event.Attempt = input.Attempt
	event.StatusCode = input.StatusCode
	event.SmtpStatusCode = input.SMTPStatusCode
	event.EnhancedStatusCode = strings.TrimSpace(input.EnhancedStatusCode)
	event.SuppressionScope = strings.TrimSpace(input.SuppressionScope)
	event.SuppressionReason = strings.TrimSpace(input.SuppressionReason)
	event.SuppressionFeedbackCount = input.SuppressionFeedbackCount
	return event, nil
}

// UsageMetric maps a delivery channel to its usage metric name for
// usage aggregation. Unknown channels map to a generic metric.
func UsageMetric(channel corbiev1.MailDeliveryChannel) string {
	switch channel {
	case corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP:
		return "egress_task.smtp"
	case corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_WEBHOOK:
		return "egress_task.webhook"
	case corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_S3:
		return "egress_task.s3"
	default:
		return ""
	}
}

// EventTypeForOutcome maps a delivery outcome string to its ledger event
// type. Unknown outcomes map to a generic terminal type.
func EventTypeForOutcome(outcome string) corbiev1.MailEventType {
	switch strings.ToLower(strings.TrimSpace(outcome)) {
	case "attempted":
		return corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_ATTEMPTED
	case "delivered", "succeeded", "success":
		return corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED
	case "deferred":
		return corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_DEFERRED
	case "expired":
		return corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED
	case "suppressed":
		return corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED
	default:
		return corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED
	}
}

// DeterministicTaskID derives a stable task ID from source, channel,
// recipient, and action so duplicate submissions converge on one identity.
func DeterministicTaskID(source, channel, recipient, action string) string {
	return deterministicUUID("task", source, channel, recipient, action).String()
}

func baseEvent(eventType corbiev1.MailEventType, channel corbiev1.MailDeliveryChannel, sourceService string, task EgressTask, attempt uint64, now time.Time) (*corbiev1.MailEvent, error) {
	if task == nil {
		return nil, fmt.Errorf("mail ledger task is nil")
	}
	metadata := task.GetMetadata()
	if metadata == nil {
		return nil, fmt.Errorf("mail ledger task metadata is nil")
	}
	payload := task.GetPayload()
	if payload == nil {
		return nil, fmt.Errorf("mail ledger task payload is nil")
	}
	originatedAt, err := TaskOriginatedAt(task)
	if err != nil {
		return nil, err
	}
	originatedAtMS := originatedAt.UnixMilli()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	eventID := deterministicUUID(
		"event",
		eventType.String(),
		channel.String(),
		metadata.GetTaskId(),
		fmt.Sprint(attempt),
	)
	sizeBytes := payload.GetSizeBytes()
	if sizeBytes < 0 {
		return nil, fmt.Errorf("mail ledger task size_bytes must not be negative: %d", sizeBytes)
	}
	return &corbiev1.MailEvent{
		EventId:                eventID.String(),
		OccurredAtUnixMs:       now.UTC().UnixMilli(),
		SchemaVersion:          SchemaVersion,
		EventType:              eventType,
		SourceService:          strings.TrimSpace(sourceService),
		TenantId:               metadata.GetTenantId(),
		ListenerId:             metadata.GetListenerId(),
		Direction:              mapDirection(metadata.GetMailDirection()),
		StreamType:             mapStreamType(metadata.GetMailStreamType()),
		DeliveryChannel:        channel,
		TaskOriginatedAtUnixMs: &originatedAtMS,
		TaskClass:              taskClass(metadata),
		MessageRef:             strings.TrimSpace(metadata.GetMessageRef()),
		TaskId:                 metadata.GetTaskId(),
		SenderDomain:           mailboxDomain(payload.GetEnvelope().GetMailFrom()),
		RecipientDomain:        recipientDomain(payload.GetEnvelope()),
		SizeBytes:              uint64(sizeBytes),
		UsageMetric:            "",
		UsageUnits:             0,
		SmtpStatusCode:         0,
		EnhancedStatusCode:     "",
		Attempt:                attempt,
		StatusCode:             0,
	}, nil
}

func taskClass(metadata *corbiev1.EgressMetadata) corbiev1.MailTaskClass {
	if metadata == nil {
		return corbiev1.MailTaskClass_MAIL_TASK_CLASS_UNSPECIFIED
	}
	action := metadata.GetRoutingDecision().GetTerminalAction()
	if action == corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN ||
		action == corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_SRS_RETURN {
		return corbiev1.MailTaskClass_MAIL_TASK_CLASS_PROTOCOL_GENERATED
	}
	return corbiev1.MailTaskClass_MAIL_TASK_CLASS_CUSTOMER_ACTION
}

func publish(ctx context.Context, pub Publisher, event *corbiev1.MailEvent) error {
	if pub == nil {
		return fmt.Errorf("mail ledger publisher is nil")
	}
	err := pub.Publish(ctx, config.DefaultLedgerWriterSubject, event, messaging.WithMessageID(event.GetEventId()))
	if err != nil && messaging.IsDuplicateMessageConflict(err) {
		// A ledger event ID is stable per logical fact, so a conflict means
		// another producer is already storing the identical event. The fact is
		// durable, and reporting the publish as failed would reject an SMTP
		// transaction whose work is queued.
		return nil
	}
	return err
}

// optionalHash validates an optional raw SHA-256 ledger field. An empty value
// means the producer has no hash for this fact, which is not an error.
func optionalHash(value []byte, field string) ([]byte, error) {
	if len(value) == 0 {
		return nil, nil
	}
	if len(value) != sha256.Size {
		return nil, fmt.Errorf("%s must be %d bytes when set", field, sha256.Size)
	}
	return append([]byte(nil), value...), nil
}

func deterministicUUID(parts ...string) uuid.UUID {
	hash := sha256.New()
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		_, _ = fmt.Fprintf(hash, "%d:", len(trimmed))
		_, _ = hash.Write([]byte(trimmed))
		_, _ = hash.Write([]byte{0})
	}
	return uuidutil.NewSHA1(eventIDNamespace, hash.Sum(nil))
}

func mapDirection(direction corbiev1.MailDirection) corbiev1.MailDirection {
	switch direction {
	case corbiev1.MailDirection_MAIL_DIRECTION_OUTBOUND:
		return corbiev1.MailDirection_MAIL_DIRECTION_OUTBOUND
	case corbiev1.MailDirection_MAIL_DIRECTION_INBOUND:
		return corbiev1.MailDirection_MAIL_DIRECTION_INBOUND
	default:
		return corbiev1.MailDirection_MAIL_DIRECTION_UNSPECIFIED
	}
}

func mapStreamType(streamType corbiev1.MailStreamType) corbiev1.MailStreamType {
	switch streamType {
	case corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL:
		return corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL
	case corbiev1.MailStreamType_MAIL_STREAM_TYPE_MARKETING:
		return corbiev1.MailStreamType_MAIL_STREAM_TYPE_MARKETING
	case corbiev1.MailStreamType_MAIL_STREAM_TYPE_SYSTEM:
		return corbiev1.MailStreamType_MAIL_STREAM_TYPE_SYSTEM
	default:
		return corbiev1.MailStreamType_MAIL_STREAM_TYPE_UNSPECIFIED
	}
}

func mailboxDomain(address string) string {
	address = strings.Trim(strings.TrimSpace(address), "<>")
	at := strings.LastIndex(address, "@")
	if at < 0 || at == len(address)-1 {
		return ""
	}
	return strings.ToLower(strings.Trim(strings.TrimSpace(address[at+1:]), "."))
}

func recipientDomain(envelope *corbiev1.Envelope) string {
	if envelope == nil || len(envelope.GetRcptTo()) == 0 {
		return ""
	}
	return mailboxDomain(envelope.GetRcptTo()[0].GetAddress())
}
