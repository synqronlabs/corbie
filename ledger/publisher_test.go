// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ledger

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
)

func TestTaskCreatedEventBuildsUsageChannelFact(t *testing.T) {
	spoolPath := writeLedgerSpool(t, "Subject: test\r\n\r\nhello")
	task := ledgerTestTask(spoolPath)

	event, err := TaskCreatedEvent(
		corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_WEBHOOK,
		SourceSMTPMTA,
		task,
		"<source@example.test>",
		time.Unix(1700000000, 0).UTC(),
	)

	require.NoError(t, err)
	assert.Equal(t, corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_TASK_CREATED, event.GetEventType())
	assert.Equal(t, corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_WEBHOOK, event.GetDeliveryChannel())
	assert.Equal(t, "egress_task.webhook", event.GetUsageMetric())
	assert.Equal(t, uint64(1), event.GetUsageUnits())
	assert.Equal(t, "<source@example.test>", event.GetMessageRef())
	assert.Equal(t, corbiev1.MailDirection_MAIL_DIRECTION_INBOUND, event.GetDirection())
	assert.Equal(t, corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL, event.GetStreamType())
	assert.Equal(t, "sender.test", event.GetSenderDomain())
	assert.Equal(t, "recipient.test", event.GetRecipientDomain())
	assert.Equal(t, time.Unix(1700000000, 0).UnixMilli(), event.GetTaskOriginatedAtUnixMs())
	assert.Equal(t, corbiev1.MailTaskClass_MAIL_TASK_CLASS_CUSTOMER_ACTION, event.GetTaskClass())

	// The delivered bytes are hashed by the edge agent that sends them, not here.
	assert.Empty(t, event.GetRenderedEmlSha256())
}

func TestExecutionEventRecordsTheRenderedHashTheAgentReported(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))
	rendered := sha256.Sum256([]byte("DKIM-Signature: x\r\nSubject: test\r\n\r\nhello"))
	input := ExecutionInput{
		Channel:           corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		EventType:         corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED,
		SourceService:     SourceSMTPMTA,
		Task:              task,
		OccurredAt:        time.Unix(1700000000, 0).UTC(),
		RenderedEMLSHA256: rendered[:],
	}

	event, err := ExecutionEvent(input)
	require.NoError(t, err)
	assert.Equal(t, rendered[:], event.GetRenderedEmlSha256())

	input.RenderedEMLSHA256 = []byte("short")
	_, err = ExecutionEvent(input)
	require.Error(t, err)
}

func TestExecutionEventBuildsAttemptFactWithoutUsage(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))

	event, err := ExecutionEvent(ExecutionInput{
		Channel:            corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		EventType:          corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED,
		SourceService:      SourceSMTPEgress,
		Task:               task,
		Attempt:            3,
		SMTPStatusCode:     550,
		EnhancedStatusCode: "5.1.1",
		OccurredAt:         time.Unix(1700000010, 0).UTC(),
	})

	require.NoError(t, err)
	assert.Equal(t, corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED, event.GetEventType())
	assert.Equal(t, uint64(3), event.GetAttempt())
	assert.Equal(t, uint32(550), event.GetSmtpStatusCode())
	assert.Equal(t, "5.1.1", event.GetEnhancedStatusCode())
	assert.Empty(t, event.GetUsageMetric())
	assert.Zero(t, event.GetUsageUnits())
	assert.Equal(t, corbiev1.MailTaskClass_MAIL_TASK_CLASS_CUSTOMER_ACTION, event.GetTaskClass())
}

func TestExecutionEventRejectsNegativeSize(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))
	task.Payload.SizeBytes = -1

	_, err := ExecutionEvent(ExecutionInput{
		Channel:       corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		EventType:     corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED,
		SourceService: SourceSMTPEgress,
		Task:          task,
		OccurredAt:    time.Unix(1700000010, 0).UTC(),
	})

	require.Error(t, err)
	assert.ErrorContains(t, err, "size_bytes")
}

func TestTaskCreatedEventDoesNotCountUsageForProtocolGeneratedDSN(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: failure\r\n\r\nfailed"))
	task.Metadata.RoutingDecision.TerminalAction = corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN

	event, err := TaskCreatedEvent(corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP, SourceSMTPEgress, task, "message-ref", time.Now())
	require.NoError(t, err)
	assert.Empty(t, event.GetUsageMetric())
	assert.Zero(t, event.GetUsageUnits())
	assert.Equal(t, corbiev1.MailTaskClass_MAIL_TASK_CLASS_PROTOCOL_GENERATED, event.GetTaskClass())
}

func TestTaskCreatedSourcePreservesOriginatingService(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))

	source, err := TaskCreatedSource(task)
	require.NoError(t, err)
	assert.Equal(t, SourceSMTPMTA, source)

	task.Metadata.MailDirection = corbiev1.MailDirection_MAIL_DIRECTION_OUTBOUND
	source, err = TaskCreatedSource(task)
	require.NoError(t, err)
	assert.Equal(t, SourceSMTPSubmission, source)

	task.Metadata.MailDirection = corbiev1.MailDirection_MAIL_DIRECTION_INBOUND
	task.Metadata.RoutingDecision.TerminalAction = corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN
	source, err = TaskCreatedSource(task)
	require.NoError(t, err)
	assert.Equal(t, SourceSMTPEgress, source)
}

func TestExecutionEventBuildsSuppressedFact(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))

	event, err := ExecutionEvent(ExecutionInput{
		Channel:                  corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		EventType:                EventTypeForOutcome("suppressed"),
		SourceService:            SourceSMTPEgress,
		Task:                     task,
		Attempt:                  2,
		SuppressionScope:         " tenant ",
		SuppressionReason:        " unsubscribe ",
		SuppressionFeedbackCount: 4,
		OccurredAt:               time.Unix(1700000010, 0).UTC(),
	})

	require.NoError(t, err)
	assert.Equal(t, corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED, event.GetEventType())
	assert.Equal(t, "tenant", event.GetSuppressionScope())
	assert.Equal(t, "unsubscribe", event.GetSuppressionReason())
	assert.Equal(t, uint64(4), event.GetSuppressionFeedbackCount())
	assert.Empty(t, event.GetUsageMetric())
	assert.Zero(t, event.GetUsageUnits())
}

func TestPublishTaskCreatedUsesDeterministicEventIDAsMessageID(t *testing.T) {
	pub := &recordingPublisher{}
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))

	err := PublishTaskCreated(context.Background(), pub, corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_S3, SourceSMTPMTA, task, "<source@example.test>")

	require.NoError(t, err)
	require.Len(t, pub.published, 1)
	assert.Equal(t, config.DefaultLedgerWriterSubject, pub.published[0].subject)
	event, ok := pub.published[0].msg.(*corbiev1.MailEvent)
	require.True(t, ok)
	assert.Equal(t, event.GetEventId(), pub.published[0].messageID)
}

func TestPublishTaskCreatedTreatsDuplicateConflictAsSuccess(t *testing.T) {
	pub := &recordingPublisher{err: duplicateMessageConflictError()}
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))

	err := PublishTaskCreated(context.Background(), pub, corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_WEBHOOK, SourceSMTPMTA, task, "<source@example.test>")

	require.NoError(t, err)
}

func TestPublishTaskCreatedReportsOtherPublishFailures(t *testing.T) {
	pub := &recordingPublisher{err: errors.New("nats: connection closed")}
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))

	err := PublishTaskCreated(context.Background(), pub, corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_WEBHOOK, SourceSMTPMTA, task, "<source@example.test>")

	require.Error(t, err)
}

func TestPublishRequiredTreatsDuplicateConflictAsSuccess(t *testing.T) {
	pub := &recordingPublisher{err: duplicateMessageConflictError()}
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))
	event, err := TaskCreatedEvent(
		corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_WEBHOOK,
		SourceSMTPMTA,
		task,
		"<source@example.test>",
		time.Unix(1700000000, 0).UTC(),
	)
	require.NoError(t, err)

	// Bounded context: a regression makes PublishRequired retry the conflict
	// instead of treating it as success, which must fail rather than hang.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	require.NoError(t, PublishRequired(ctx, pub, event, nil))
}

func TestPublishAcceptanceBatchRequiredTreatsDuplicateConflictAsSuccess(t *testing.T) {
	pub := &recordingPublisher{err: duplicateMessageConflictError()}
	batchID := uuid.New().String()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := PublishAcceptanceBatchRequired(ctx, pub, batchID, []AcceptanceInput{{
		EventType:      corbiev1.MailEventType_MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED,
		SourceService:  SourceSMTPMTA,
		TenantID:       uuid.New().String(),
		ListenerID:     uuid.New().String(),
		Direction:      corbiev1.MailDirection_MAIL_DIRECTION_INBOUND,
		StreamType:     corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
		TransactionRef: uuid.New().String(),
		Sender:         "sender@sender.test",
		SizeBytes:      128,
		OccurredAt:     time.Unix(1700000000, 0).UTC(),
	}})

	require.NoError(t, err)
}

// duplicateMessageConflictError reports the JetStream response for a message
// whose Nats-Msg-Id is still being stored by another producer.
func duplicateMessageConflictError() error {
	return &jetstream.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"}
}

func TestPublishAcceptanceBatchUsesStableBatchIdentity(t *testing.T) {
	pub := &recordingPublisher{}
	batchID := uuid.New().String()
	acceptedAt := time.Unix(1700000000, 123000000).UTC()
	acceptedHash := sha256.Sum256([]byte("Subject: accepted\r\n\r\nbody\r\n"))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := PublishAcceptanceBatchRequired(ctx, pub, batchID, []AcceptanceInput{{
		EventType:         corbiev1.MailEventType_MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED,
		SourceService:     SourceSMTPMTA,
		TenantID:          uuid.New().String(),
		ListenerID:        uuid.New().String(),
		Direction:         corbiev1.MailDirection_MAIL_DIRECTION_INBOUND,
		StreamType:        corbiev1.MailStreamType_MAIL_STREAM_TYPE_MARKETING,
		TransactionRef:    batchID,
		Sender:            "Sender@Example.COM",
		SizeBytes:         42,
		OccurredAt:        acceptedAt,
		AcceptedEMLSHA256: acceptedHash[:],
	}})

	require.NoError(t, err)
	require.Len(t, pub.published, 1)
	assert.Equal(t, config.DefaultLedgerWriterBatchSubject, pub.published[0].subject)
	assert.Equal(t, batchID, pub.published[0].messageID)
	batch, ok := pub.published[0].msg.(*corbiev1.MailEventBatch)
	require.True(t, ok)
	require.Len(t, batch.GetEvents(), 1)
	event := batch.GetEvents()[0]
	assert.Equal(t, batchID, event.GetMessageRef())
	assert.Equal(t, acceptedAt.UnixMilli(), event.GetOccurredAtUnixMs())
	assert.Equal(t, "example.com", event.GetSenderDomain())
	assert.Equal(t, corbiev1.MailStreamType_MAIL_STREAM_TYPE_MARKETING, event.GetStreamType())
	assert.Equal(t, acceptedHash[:], event.GetAcceptedEmlSha256())
}

func TestAcceptanceEventRejectsMalformedAcceptedHash(t *testing.T) {
	_, err := AcceptanceEvent(AcceptanceInput{
		EventType:         corbiev1.MailEventType_MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED,
		SourceService:     SourceSMTPMTA,
		TenantID:          uuid.New().String(),
		ListenerID:        uuid.New().String(),
		Direction:         corbiev1.MailDirection_MAIL_DIRECTION_INBOUND,
		StreamType:        corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
		TransactionRef:    uuid.New().String(),
		OccurredAt:        time.Unix(1700000000, 0),
		AcceptedEMLSHA256: []byte{0x01, 0x02},
	})

	require.ErrorContains(t, err, "accepted_eml_sha256")
}

func TestAcceptanceBatchIsStableAcrossRebuild(t *testing.T) {
	batchID := uuid.New().String()
	input := AcceptanceInput{
		EventType:      corbiev1.MailEventType_MAIL_EVENT_TYPE_MESSAGE_SUBMISSION_ACCEPTED,
		SourceService:  SourceSMTPSubmission,
		TenantID:       uuid.New().String(),
		ListenerID:     uuid.New().String(),
		Direction:      corbiev1.MailDirection_MAIL_DIRECTION_OUTBOUND,
		StreamType:     corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
		TransactionRef: batchID,
		Sender:         "sender@example.test",
		SizeBytes:      100,
		OccurredAt:     time.Unix(1700000000, 123000000).UTC(),
	}

	first, err := AcceptanceBatch(batchID, []AcceptanceInput{input})
	require.NoError(t, err)
	second, err := AcceptanceBatch(batchID, []AcceptanceInput{input})
	require.NoError(t, err)

	assert.True(t, proto.Equal(first, second))
}

func TestMTAAcceptanceEventCarriesRspamdScanUnit(t *testing.T) {
	input := AcceptanceInput{
		EventType:      corbiev1.MailEventType_MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED,
		SourceService:  SourceSMTPMTA,
		TenantID:       uuid.New().String(),
		ListenerID:     uuid.New().String(),
		Direction:      corbiev1.MailDirection_MAIL_DIRECTION_INBOUND,
		StreamType:     corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
		TransactionRef: uuid.New().String(),
		OccurredAt:     time.Unix(1700000000, 0).UTC(),
	}
	unscanned, err := AcceptanceEvent(input)
	require.NoError(t, err)
	assert.Empty(t, unscanned.GetUsageMetric())
	assert.Zero(t, unscanned.GetUsageUnits())

	input.RspamdScanUnits = 1
	scanned, err := AcceptanceEvent(input)
	require.NoError(t, err)
	assert.Equal(t, MetricRspamdScanUnit, scanned.GetUsageMetric())
	assert.Equal(t, uint64(1), scanned.GetUsageUnits())
	assert.Equal(t, unscanned.GetEventId(), scanned.GetEventId(), "usage must not change the event identity")
}

func TestTaskCreatedEventIsStableAcrossRepublish(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))
	first, err := TaskCreatedEvent(corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP, SourceSMTPEgress, task, "message-ref", time.Unix(1700000000, 0))
	require.NoError(t, err)
	second, err := TaskCreatedEvent(corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP, SourceSMTPEgress, task, "message-ref", time.Unix(1700000000, 0))
	require.NoError(t, err)

	assert.Equal(t, first.GetEventId(), second.GetEventId())
	assert.Equal(t, first.GetOccurredAtUnixMs(), second.GetOccurredAtUnixMs())
}

func TestDeterministicTaskIDIsStable(t *testing.T) {
	first := DeterministicTaskID("<source@example.test>", "smtp", "user@example.test", "relay")
	second := DeterministicTaskID("<source@example.test>", "smtp", "user@example.test", "relay")
	other := DeterministicTaskID("<source@example.test>", "smtp", "other@example.test", "relay")

	assert.Equal(t, first, second)
	assert.NotEqual(t, first, other)
	_, err := uuid.Parse(first)
	require.NoError(t, err)
}

func TestForwardingDSNReceivedEventCorrelatesOriginalTask(t *testing.T) {
	taskID := uuid.New().String()
	event, err := ForwardingDSNReceivedEvent(ForwardingDSN{
		TenantID:        uuid.New().String(),
		ListenerID:      uuid.New().String(),
		TaskID:          taskID,
		MessageRef:      "message-ref",
		RecipientDomain: "example.net",
		SignalType:      "hard_bounce",
		SMTPStatus:      550,
		EnhancedStatus:  "5.1.1",
		Fingerprint:     []byte("fingerprint"),
		Relayed:         true,
	}, time.Now())
	require.NoError(t, err)
	assert.Equal(t, taskID, event.GetTaskId())
	assert.Equal(t, corbiev1.MailEventType_MAIL_EVENT_TYPE_FEEDBACK_DSN_RECEIVED, event.GetEventType())

	suppressed, err := ForwardingDSNReceivedEvent(ForwardingDSN{
		TenantID: uuid.New().String(), ListenerID: uuid.New().String(), TaskID: taskID,
		MessageRef: "message-ref", RecipientDomain: "example.net", SignalType: "unauthenticated",
		Fingerprint: []byte("other"),
	}, time.Now())
	require.NoError(t, err)
	assert.Equal(t, corbiev1.MailEventType_MAIL_EVENT_TYPE_FORWARDING_DSN_SUPPRESSED, suppressed.GetEventType())
}

func ledgerTestTask(spoolPath string) *corbiev1.SmtpEgressTask {
	return &corbiev1.SmtpEgressTask{
		Metadata: &corbiev1.EgressMetadata{
			TaskId:          uuid.New().String(),
			TenantId:        uuid.New().String(),
			ListenerId:      uuid.New().String(),
			AcceptedAtUtc:   1700000000,
			MailDirection:   corbiev1.MailDirection_MAIL_DIRECTION_INBOUND,
			MailStreamType:  corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
			RoutingDecision: &corbiev1.RoutingDecision{TerminalAction: corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY},
		},
		Payload: &corbiev1.Payload{
			SizeBytes: int64(len("Subject: test\r\n\r\nhello")),
			SpoolKey:  spoolPath,
			Envelope: &corbiev1.Envelope{
				MailFrom: "sender@sender.test",
				RcptTo:   []*corbiev1.Recipient{{Address: "recipient@recipient.test"}},
			},
		},
	}
}

func writeLedgerSpool(t *testing.T, body string) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "message-*.eml")
	require.NoError(t, err)
	_, err = file.WriteString(body)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	return file.Name()
}

type recordingPublisher struct {
	err       error
	published []publishedMessage
}

type publishedMessage struct {
	subject   string
	msg       proto.Message
	messageID string
}

func (p *recordingPublisher) Publish(_ context.Context, subject string, msg proto.Message, opts ...messaging.PublishOption) error {
	record := publishedMessage{subject: subject, msg: msg}
	for _, opt := range opts {
		record.messageID = reflect.ValueOf(opt).FieldByName("messageID").String()
	}
	p.published = append(p.published, record)
	return p.err
}
