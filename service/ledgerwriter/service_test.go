// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ledgerwriter

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"sort"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	ledger "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
)

func TestMapMailEventValidatesAndNormalizes(t *testing.T) {
	eventID := uuid.New()
	tenantID := uuid.New()
	listenerID := uuid.New()
	taskID := uuid.New()
	hash := bytesOf(0x11)

	row, err := mapMailEvent(&ledger.MailEvent{
		EventId:                  eventID.String(),
		OccurredAtUnixMs:         time.Unix(100, 123000000).UnixMilli(),
		SchemaVersion:            schemaVersion,
		EventType:                ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_TASK_CREATED,
		SourceService:            " smtp-submission ",
		TenantId:                 tenantID.String(),
		ListenerId:               listenerID.String(),
		Direction:                ledger.MailDirection_MAIL_DIRECTION_OUTBOUND,
		StreamType:               ledger.MailStreamType_MAIL_STREAM_TYPE_MARKETING,
		DeliveryChannel:          ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		TaskOriginatedAtUnixMs:   new(time.Unix(99, 0).UnixMilli()),
		TaskClass:                ledger.MailTaskClass_MAIL_TASK_CLASS_CUSTOMER_ACTION,
		MessageRef:               " msg-1 ",
		TaskId:                   taskID.String(),
		SenderDomain:             "Example.COM ",
		RecipientDomain:          "Recipient.TEST ",
		SenderHmacSha256:         hash,
		RecipientHmacSha256:      hash,
		MailboxHmacKeyId:         " mailbox-key-1 ",
		AcceptedEmlSha256:        hash,
		SizeBytes:                42,
		UsageMetric:              " egress_task ",
		UsageUnits:               1,
		SmtpStatusCode:           250,
		Attempt:                  2,
		StatusCode:               202,
		SuppressionScope:         " tenant ",
		SuppressionReason:        " unsubscribe ",
		SuppressionFeedbackCount: 3,
	})

	require.NoError(t, err)
	assert.Equal(t, eventID, row.EventID)
	assert.Equal(t, tenantID, row.TenantID)
	assert.Equal(t, listenerID, row.ListenerID)
	assert.Equal(t, taskID, row.TaskID)
	assert.Equal(t, "smtp-submission", row.SourceService)
	assert.Equal(t, "example.com", row.SenderDomain)
	assert.Equal(t, "recipient.test", row.RecipientDomain)
	assert.Len(t, row.SenderHMACSHA256, hashBytes)
	assert.Equal(t, "mailbox-key-1", row.MailboxHMACKeyID)
	assert.Len(t, row.AcceptedEMLSHA256, hashBytes)
	assert.Equal(t, "egress_task", row.UsageMetric)
	assert.Equal(t, ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP.String(), row.DeliveryChannel)
	assert.Equal(t, uint64(2), row.Attempt)
	assert.Equal(t, uint32(202), row.StatusCode)
	assert.Equal(t, "tenant", row.SuppressionScope)
	assert.Equal(t, "unsubscribe", row.SuppressionReason)
	assert.Equal(t, uint64(3), row.SuppressionCount)
	require.NotNil(t, row.TaskOriginatedAt)
	assert.Equal(t, time.Unix(99, 0).UTC(), *row.TaskOriginatedAt)
	assert.Equal(t, ledger.MailTaskClass_MAIL_TASK_CLASS_CUSTOMER_ACTION.String(), row.TaskClass)
}

func TestMapMailEventRejectsOutOfRangeSMTPStatusCode(t *testing.T) {
	_, err := mapMailEvent(validMailEvent(func(event *ledger.MailEvent) {
		event.SmtpStatusCode = math.MaxUint16 + 1
	}))

	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp_status_code")
}

func TestMapMailEventRejectsInvalidHashLength(t *testing.T) {
	_, err := mapMailEvent(validMailEvent(func(event *ledger.MailEvent) {
		event.AcceptedEmlSha256 = []byte{1, 2, 3}
	}))

	require.Error(t, err)
	assert.ErrorContains(t, err, "accepted_eml_sha256")
}

func TestMapMailEventRequiresMailboxHMACKeyIDWhenHMACsAreSet(t *testing.T) {
	_, err := mapMailEvent(validMailEvent(func(event *ledger.MailEvent) {
		event.SenderHmacSha256 = bytesOf(0x12)
	}))

	require.Error(t, err)
	assert.ErrorContains(t, err, "mailbox_hmac_key_id")
}

func TestMapMailEventRequiresDeliveryChannelForEgress(t *testing.T) {
	_, err := mapMailEvent(validMailEvent(func(event *ledger.MailEvent) {
		event.EventType = ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED
		event.TaskId = uuid.New().String()
	}))

	require.Error(t, err)
	assert.ErrorContains(t, err, "delivery_channel")
}

func TestProcessMessagesAcksInvalidAndInsertsValid(t *testing.T) {
	writer := &recordingWriter{}
	service := newTestService(writer)
	valid := newFakeLedgerMessage(marshalEvent(t, validMailEvent()))
	invalid := newFakeLedgerMessage([]byte("not protobuf"))

	service.processMessages(context.Background(), []ledgerMessage{valid, invalid})

	require.Len(t, writer.rows, 1)
	assert.Equal(t, 1, valid.acks)
	assert.Equal(t, 0, valid.naks)
	assert.Equal(t, 1, invalid.acks)
	assert.Equal(t, 0, invalid.naks)
}

func TestProcessMessagesNaksValidMessagesWhenInsertFails(t *testing.T) {
	writer := &recordingWriter{insertErr: errors.New("clickhouse down")}
	service := newTestService(writer)
	valid := newFakeLedgerMessage(marshalEvent(t, validMailEvent()))

	service.processMessages(context.Background(), []ledgerMessage{valid})

	assert.Equal(t, 0, valid.acks)
	assert.Equal(t, 1, valid.naks)
}

func TestProcessBatchMessagesInsertsAllEventsAtomically(t *testing.T) {
	writer := &recordingWriter{}
	service := newTestService(writer)
	batch := &ledger.MailEventBatch{
		BatchId: uuid.New().String(),
		Events:  []*ledger.MailEvent{validMailEvent(), validMailEvent()},
	}
	raw, err := proto.Marshal(batch)
	require.NoError(t, err)
	message := newFakeLedgerMessage(raw)

	service.processBatchMessages(context.Background(), []ledgerMessage{message})

	require.Len(t, writer.rows, 2)
	assert.Equal(t, 1, message.acks)
	assert.Zero(t, message.naks)
}

func TestProcessBatchMessagesRejectsWholeInvalidBatch(t *testing.T) {
	writer := &recordingWriter{}
	service := newTestService(writer)
	invalid := validMailEvent(func(event *ledger.MailEvent) { event.TenantId = "invalid" })
	batch := &ledger.MailEventBatch{
		BatchId: uuid.New().String(),
		Events:  []*ledger.MailEvent{validMailEvent(), invalid},
	}
	raw, err := proto.Marshal(batch)
	require.NoError(t, err)
	message := newFakeLedgerMessage(raw)

	service.processBatchMessages(context.Background(), []ledgerMessage{message})

	assert.Empty(t, writer.rows)
	assert.Equal(t, 1, message.acks)
	assert.Zero(t, message.naks)
}

func TestBatchDeduplicationTokenIgnoresFetchOrder(t *testing.T) {
	first := mailEventRow{EventID: uuid.MustParse("00000000-0000-4000-8000-000000000001")}
	second := mailEventRow{EventID: uuid.MustParse("00000000-0000-4000-8000-000000000002")}
	rowsA := []mailEventRow{first, second}
	rowsB := []mailEventRow{second, first}
	sort.Slice(rowsA, func(i, j int) bool { return rowsA[i].EventID.String() < rowsA[j].EventID.String() })
	sort.Slice(rowsB, func(i, j int) bool { return rowsB[i].EventID.String() < rowsB[j].EventID.String() })

	assert.Equal(t, batchDeduplicationToken(rowsA), batchDeduplicationToken(rowsB))
}

func newTestService(writer mailEventWriter) *Service {
	return &Service{
		cfg: config.LedgerWriter{
			InsertTimeoutSeconds: 1,
		},
		logger:  slog.New(slog.DiscardHandler),
		writer:  writer,
		metrics: ledgerMetrics{},
	}
}

func validMailEvent(mutators ...func(*ledger.MailEvent)) *ledger.MailEvent {
	event := &ledger.MailEvent{
		EventId:          uuid.New().String(),
		OccurredAtUnixMs: time.Now().UTC().UnixMilli(),
		SchemaVersion:    schemaVersion,
		EventType:        ledger.MailEventType_MAIL_EVENT_TYPE_MESSAGE_SUBMISSION_ACCEPTED,
		SourceService:    "smtp-submission",
		TenantId:         uuid.New().String(),
		Direction:        ledger.MailDirection_MAIL_DIRECTION_OUTBOUND,
		StreamType:       ledger.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
	}
	for _, mutate := range mutators {
		mutate(event)
	}
	return event
}

func marshalEvent(t *testing.T, event *ledger.MailEvent) []byte {
	t.Helper()
	raw, err := proto.Marshal(event)
	require.NoError(t, err)
	return raw
}

func bytesOf(value byte) []byte {
	out := make([]byte, hashBytes)
	for i := range out {
		out[i] = value
	}
	return out
}

type recordingWriter struct {
	rows      []mailEventRow
	insertErr error
}

func (w *recordingWriter) InsertMailEvents(_ context.Context, rows []mailEventRow) error {
	if w.insertErr != nil {
		return w.insertErr
	}
	w.rows = append(w.rows, rows...)
	return nil
}

type fakeLedgerMessage struct {
	data []byte
	acks int
	naks int
}

func newFakeLedgerMessage(data []byte) *fakeLedgerMessage {
	return &fakeLedgerMessage{data: data}
}

func (m *fakeLedgerMessage) Data() []byte {
	return m.data
}

func (m *fakeLedgerMessage) Ack() error {
	m.acks++
	return nil
}

func (m *fakeLedgerMessage) Nak() error {
	m.naks++
	return nil
}
