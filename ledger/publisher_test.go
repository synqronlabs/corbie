package ledger

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	billingmetrics "github.com/synqronlabs/corbie-cloud/billing/metrics"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	ledger "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
)

func TestTaskCreatedEventBuildsBillableChannelFact(t *testing.T) {
	spoolPath := writeLedgerSpool(t, "Subject: test\r\n\r\nhello")
	task := ledgerTestTask(spoolPath)

	event, err := TaskCreatedEvent(
		ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_WEBHOOK,
		SourceSMTPMTA,
		task,
		"<source@example.test>",
		time.Unix(1700000000, 0).UTC(),
	)

	require.NoError(t, err)
	assert.Equal(t, ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_TASK_CREATED, event.GetEventType())
	assert.Equal(t, ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_WEBHOOK, event.GetDeliveryChannel())
	assert.Equal(t, "egress_task.webhook", event.GetBillableMetric())
	assert.Equal(t, uint64(1), event.GetBillableUnits())
	assert.Equal(t, "<source@example.test>", event.GetMessageRef())
	assert.Equal(t, ledger.MailDirection_MAIL_DIRECTION_INBOUND, event.GetDirection())
	assert.Equal(t, ledger.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL, event.GetStreamType())
	assert.Equal(t, "sender.test", event.GetSenderDomain())
	assert.Equal(t, "recipient.test", event.GetRecipientDomain())
	assert.Equal(t, time.Unix(1700000000, 0).UnixMilli(), event.GetTaskOriginatedAtUnixMs())
	assert.Equal(t, ledger.MailTaskClass_MAIL_TASK_CLASS_CUSTOMER_ACTION, event.GetTaskClass())

	expectedHash := sha256.Sum256([]byte("Subject: test\r\n\r\nhello"))
	assert.Equal(t, expectedHash[:], event.GetRenderedEmlSha256())
}

func TestExecutionEventBuildsAttemptFactWithoutBilling(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))

	event, err := ExecutionEvent(ExecutionInput{
		Channel:            ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		EventType:          ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED,
		SourceService:      SourceSMTPEgress,
		Task:               task,
		Attempt:            3,
		SMTPStatusCode:     550,
		EnhancedStatusCode: "5.1.1",
		OccurredAt:         time.Unix(1700000010, 0).UTC(),
	})

	require.NoError(t, err)
	assert.Equal(t, ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED, event.GetEventType())
	assert.Equal(t, uint64(3), event.GetAttempt())
	assert.Equal(t, uint32(550), event.GetSmtpStatusCode())
	assert.Equal(t, "5.1.1", event.GetEnhancedStatusCode())
	assert.Empty(t, event.GetBillableMetric())
	assert.Zero(t, event.GetBillableUnits())
	assert.Equal(t, ledger.MailTaskClass_MAIL_TASK_CLASS_CUSTOMER_ACTION, event.GetTaskClass())
}

func TestExecutionEventRejectsNegativeSize(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))
	task.Payload.SizeBytes = -1

	_, err := ExecutionEvent(ExecutionInput{
		Channel:       ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		EventType:     ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED,
		SourceService: SourceSMTPEgress,
		Task:          task,
		OccurredAt:    time.Unix(1700000010, 0).UTC(),
	})

	require.Error(t, err)
	assert.ErrorContains(t, err, "size_bytes")
}

func TestTaskCreatedEventDoesNotBillProtocolGeneratedDSN(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: failure\r\n\r\nfailed"))
	task.Metadata.RoutingDecision.TerminalAction = events.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN

	event, err := TaskCreatedEvent(ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP, SourceSMTPEgress, task, "message-ref", time.Now())
	require.NoError(t, err)
	assert.Empty(t, event.GetBillableMetric())
	assert.Zero(t, event.GetBillableUnits())
	assert.Equal(t, ledger.MailTaskClass_MAIL_TASK_CLASS_PROTOCOL_GENERATED, event.GetTaskClass())
}

func TestTaskCreatedSourcePreservesOriginatingService(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))

	source, err := TaskCreatedSource(task)
	require.NoError(t, err)
	assert.Equal(t, SourceSMTPMTA, source)

	task.Metadata.MailDirection = events.MailDirection_MAIL_DIRECTION_OUTBOUND
	source, err = TaskCreatedSource(task)
	require.NoError(t, err)
	assert.Equal(t, SourceSMTPSubmission, source)

	task.Metadata.MailDirection = events.MailDirection_MAIL_DIRECTION_INBOUND
	task.Metadata.RoutingDecision.TerminalAction = events.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN
	source, err = TaskCreatedSource(task)
	require.NoError(t, err)
	assert.Equal(t, SourceSMTPEgress, source)
}

func TestExecutionEventBuildsSuppressedFact(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))

	event, err := ExecutionEvent(ExecutionInput{
		Channel:                  ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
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
	assert.Equal(t, ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED, event.GetEventType())
	assert.Equal(t, "tenant", event.GetSuppressionScope())
	assert.Equal(t, "unsubscribe", event.GetSuppressionReason())
	assert.Equal(t, uint64(4), event.GetSuppressionFeedbackCount())
	assert.Empty(t, event.GetBillableMetric())
	assert.Zero(t, event.GetBillableUnits())
}

func TestPublishTaskCreatedUsesDeterministicEventIDAsMessageID(t *testing.T) {
	pub := &recordingPublisher{}
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))

	err := PublishTaskCreated(context.Background(), pub, ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_S3, SourceSMTPMTA, task, "<source@example.test>")

	require.NoError(t, err)
	require.Len(t, pub.published, 1)
	assert.Equal(t, config.DefaultLedgerWriterSubject, pub.published[0].subject)
	event, ok := pub.published[0].msg.(*ledger.MailEvent)
	require.True(t, ok)
	assert.Equal(t, event.GetEventId(), pub.published[0].messageID)
}

func TestPublishTaskCreatedTreatsDuplicateConflictAsSuccess(t *testing.T) {
	pub := &recordingPublisher{err: duplicateMessageConflictError()}
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))

	err := PublishTaskCreated(context.Background(), pub, ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_WEBHOOK, SourceSMTPMTA, task, "<source@example.test>")

	require.NoError(t, err)
}

func TestPublishTaskCreatedReportsOtherPublishFailures(t *testing.T) {
	pub := &recordingPublisher{err: errors.New("nats: connection closed")}
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))

	err := PublishTaskCreated(context.Background(), pub, ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_WEBHOOK, SourceSMTPMTA, task, "<source@example.test>")

	require.Error(t, err)
}

func TestPublishRequiredTreatsDuplicateConflictAsSuccess(t *testing.T) {
	pub := &recordingPublisher{err: duplicateMessageConflictError()}
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))
	event, err := TaskCreatedEvent(
		ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_WEBHOOK,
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
	batchID := uuid.NewString()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := PublishAcceptanceBatchRequired(ctx, pub, batchID, []AcceptanceInput{{
		EventType:      ledger.MailEventType_MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED,
		SourceService:  SourceSMTPMTA,
		TenantID:       uuid.NewString(),
		ListenerID:     uuid.NewString(),
		Direction:      events.MailDirection_MAIL_DIRECTION_INBOUND,
		StreamType:     events.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
		TransactionRef: uuid.NewString(),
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
	batchID := uuid.NewString()
	acceptedAt := time.Unix(1700000000, 123000000).UTC()
	acceptedHash := sha256.Sum256([]byte("Subject: accepted\r\n\r\nbody\r\n"))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := PublishAcceptanceBatchRequired(ctx, pub, batchID, []AcceptanceInput{{
		EventType:         ledger.MailEventType_MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED,
		SourceService:     SourceSMTPMTA,
		TenantID:          uuid.NewString(),
		ListenerID:        uuid.NewString(),
		Direction:         events.MailDirection_MAIL_DIRECTION_INBOUND,
		StreamType:        events.MailStreamType_MAIL_STREAM_TYPE_MARKETING,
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
	batch, ok := pub.published[0].msg.(*ledger.MailEventBatch)
	require.True(t, ok)
	require.Len(t, batch.GetEvents(), 1)
	event := batch.GetEvents()[0]
	assert.Equal(t, batchID, event.GetMessageRef())
	assert.Equal(t, acceptedAt.UnixMilli(), event.GetOccurredAtUnixMs())
	assert.Equal(t, "example.com", event.GetSenderDomain())
	assert.Equal(t, ledger.MailStreamType_MAIL_STREAM_TYPE_MARKETING, event.GetStreamType())
	assert.Equal(t, acceptedHash[:], event.GetAcceptedEmlSha256())
}

func TestAcceptanceEventRejectsMalformedAcceptedHash(t *testing.T) {
	_, err := AcceptanceEvent(AcceptanceInput{
		EventType:         ledger.MailEventType_MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED,
		SourceService:     SourceSMTPMTA,
		TenantID:          uuid.NewString(),
		ListenerID:        uuid.NewString(),
		Direction:         events.MailDirection_MAIL_DIRECTION_INBOUND,
		StreamType:        events.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
		TransactionRef:    uuid.NewString(),
		OccurredAt:        time.Unix(1700000000, 0),
		AcceptedEMLSHA256: []byte{0x01, 0x02},
	})

	require.ErrorContains(t, err, "accepted_eml_sha256")
}

func TestAcceptanceBatchIsStableAcrossRebuild(t *testing.T) {
	batchID := uuid.NewString()
	input := AcceptanceInput{
		EventType:      ledger.MailEventType_MAIL_EVENT_TYPE_MESSAGE_SUBMISSION_ACCEPTED,
		SourceService:  SourceSMTPSubmission,
		TenantID:       uuid.NewString(),
		ListenerID:     uuid.NewString(),
		Direction:      events.MailDirection_MAIL_DIRECTION_OUTBOUND,
		StreamType:     events.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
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
		EventType:      ledger.MailEventType_MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED,
		SourceService:  SourceSMTPMTA,
		TenantID:       uuid.NewString(),
		ListenerID:     uuid.NewString(),
		Direction:      events.MailDirection_MAIL_DIRECTION_INBOUND,
		StreamType:     events.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
		TransactionRef: uuid.NewString(),
		OccurredAt:     time.Unix(1700000000, 0).UTC(),
	}
	unscanned, err := AcceptanceEvent(input)
	require.NoError(t, err)
	assert.Empty(t, unscanned.GetBillableMetric())
	assert.Zero(t, unscanned.GetBillableUnits())

	input.RspamdScanUnits = 1
	scanned, err := AcceptanceEvent(input)
	require.NoError(t, err)
	assert.Equal(t, billingmetrics.MetricRspamdScanUnit, scanned.GetBillableMetric())
	assert.Equal(t, uint64(1), scanned.GetBillableUnits())
	assert.Equal(t, unscanned.GetEventId(), scanned.GetEventId(), "billing must not change the event identity")
}

func TestTaskCreatedEventIsStableAcrossRepublish(t *testing.T) {
	task := ledgerTestTask(writeLedgerSpool(t, "Subject: test\r\n\r\nhello"))
	first, err := TaskCreatedEvent(ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP, SourceSMTPEgress, task, "message-ref", time.Unix(1700000000, 0))
	require.NoError(t, err)
	second, err := TaskCreatedEvent(ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP, SourceSMTPEgress, task, "message-ref", time.Unix(1700000000, 0))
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
	taskID := uuid.NewString()
	event, err := ForwardingDSNReceivedEvent(
		uuid.NewString(),
		uuid.NewString(),
		taskID,
		"message-ref",
		"example.net",
		"hard_bounce",
		550,
		"5.1.1",
		[]byte("fingerprint"),
		true,
		time.Now(),
	)
	require.NoError(t, err)
	assert.Equal(t, taskID, event.GetTaskId())
	assert.Equal(t, ledger.MailEventType_MAIL_EVENT_TYPE_FEEDBACK_DSN_RECEIVED, event.GetEventType())

	suppressed, err := ForwardingDSNReceivedEvent(uuid.NewString(), uuid.NewString(), taskID, "message-ref", "example.net", "unauthenticated", 0, "", []byte("other"), false, time.Now())
	require.NoError(t, err)
	assert.Equal(t, ledger.MailEventType_MAIL_EVENT_TYPE_FORWARDING_DSN_SUPPRESSED, suppressed.GetEventType())
}

func ledgerTestTask(spoolPath string) *events.SmtpEgressTask {
	return &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{
			TaskId:          uuid.NewString(),
			TenantId:        uuid.NewString(),
			ListenerId:      uuid.NewString(),
			AcceptedAtUtc:   1700000000,
			MailDirection:   events.MailDirection_MAIL_DIRECTION_INBOUND,
			MailStreamType:  events.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
			RoutingDecision: &events.RoutingDecision{TerminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY},
		},
		Payload: &events.Payload{
			SizeBytes: int64(len("Subject: test\r\n\r\nhello")),
			SpoolPath: spoolPath,
			Envelope: &events.Envelope{
				MailFrom: "sender@sender.test",
				RcptTo:   []*events.Recipient{{Address: "recipient@recipient.test"}},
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
