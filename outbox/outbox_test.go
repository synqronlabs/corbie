// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package outbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

type testStore struct {
	row       db.SmtpGeneratedTaskOutbox
	claimErr  error
	completed int64
	retried   int64
	retryArg  db.RetryGeneratedTaskOutboxParams
}

func (s *testStore) ClaimNextGeneratedTaskOutbox(context.Context, db.ClaimNextGeneratedTaskOutboxParams) (db.SmtpGeneratedTaskOutbox, error) {
	if s.claimErr != nil {
		return db.SmtpGeneratedTaskOutbox{}, s.claimErr
	}
	s.claimErr = pgx.ErrNoRows
	return s.row, nil
}

func (s *testStore) CompleteGeneratedTaskOutbox(context.Context, db.CompleteGeneratedTaskOutboxParams) (int64, error) {
	s.completed++
	return 1, nil
}

func (s *testStore) RetryGeneratedTaskOutbox(_ context.Context, arg db.RetryGeneratedTaskOutboxParams) (int64, error) {
	s.retried++
	s.retryArg = arg
	return 1, nil
}

func (s *testStore) DeleteFinishedGeneratedTaskOutbox(context.Context, db.DeleteFinishedGeneratedTaskOutboxParams) (int64, error) {
	return 0, nil
}

type testPublisher struct {
	messages []protoreflect.ProtoMessage
	traces   []trace.TraceID
	err      error
	failAt   int
	calls    int
}

func (p *testPublisher) Publish(ctx context.Context, _ string, message protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
	p.calls++
	p.traces = append(p.traces, trace.SpanContextFromContext(ctx).TraceID())
	if p.err != nil && (p.failAt == 0 || p.calls == p.failAt) {
		return p.err
	}
	p.messages = append(p.messages, message)
	return nil
}

func TestDispatcherPublishesTaskAndLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dsn.eml")
	require.NoError(t, os.WriteFile(path, []byte("From: mailer-daemon@example.test\r\n\r\nfailed"), 0o600))
	taskID := uuid.New()
	originatedAt := time.Now().UTC()
	originatedAtUnixMS := originatedAt.UnixMilli()
	task := &corbiev1.SmtpEgressTask{
		Metadata: &corbiev1.EgressMetadata{TaskId: taskID.String(), TenantId: uuid.New().String(), ListenerId: uuid.New().String(), AcceptedAtUtc: originatedAt.Unix(), TaskOriginatedAtUnixMs: &originatedAtUnixMS, MailDirection: corbiev1.MailDirection_MAIL_DIRECTION_INBOUND, MailStreamType: corbiev1.MailStreamType_MAIL_STREAM_TYPE_SYSTEM, RoutingDecision: &corbiev1.RoutingDecision{TerminalAction: corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN}},
		Payload:  &corbiev1.Payload{SpoolKey: path, SizeBytes: 48, Envelope: &corbiev1.Envelope{MailFrom: "<>", RcptTo: []*corbiev1.Recipient{{Address: "sender@example.net"}}}},
	}
	data, err := proto.Marshal(task)
	require.NoError(t, err)
	store := &testStore{row: db.SmtpGeneratedTaskOutbox{ID: taskID, TaskID: taskID, Subject: "smtp.egress.pool.test", TaskPayload: data, AttemptCount: 1}}
	publisher := &testPublisher{}
	dispatcher := &Dispatcher{Owner: "smtp-egress", Store: store, Publisher: publisher}

	processed, err := dispatcher.ProcessNext(t.Context())
	require.NoError(t, err)
	assert.True(t, processed)
	assert.EqualValues(t, 1, store.completed)
	assert.Zero(t, store.retried)
	require.Len(t, publisher.messages, 2)
}

func TestDispatcherRetriesPublishFailure(t *testing.T) {
	task := &corbiev1.SmtpEgressTask{Metadata: &corbiev1.EgressMetadata{TaskId: uuid.New().String()}}
	data, err := proto.Marshal(task)
	require.NoError(t, err)
	store := &testStore{row: db.SmtpGeneratedTaskOutbox{ID: uuid.New(), TaskID: uuid.New(), Subject: "smtp.egress.pool.test", TaskPayload: data, AttemptCount: 99}}
	dispatcher := &Dispatcher{Owner: "smtp-egress", Store: store, Publisher: &testPublisher{err: errors.New("unavailable")}}

	processed, err := dispatcher.ProcessNext(t.Context())
	require.Error(t, err)
	assert.True(t, processed)
	assert.Zero(t, store.completed)
	assert.EqualValues(t, 1, store.retried)
	assert.False(t, store.retryArg.DeadLetter)
}

func TestDispatcherPublishesEventOnlyRow(t *testing.T) {
	event := &corbiev1.MailEvent{EventId: uuid.New().String()}
	eventData, err := proto.Marshal(event)
	require.NoError(t, err)
	store := &testStore{row: db.SmtpGeneratedTaskOutbox{
		ID:                 uuid.New(),
		TaskID:             uuid.New(),
		LedgerEventPayload: eventData,
		AttemptCount:       1,
	}}
	publisher := &testPublisher{}
	dispatcher := &Dispatcher{Owner: "smtp-mta", Store: store, Publisher: publisher}

	processed, err := dispatcher.ProcessNext(t.Context())
	require.NoError(t, err)
	assert.True(t, processed)
	require.Len(t, publisher.messages, 1)
	assert.IsType(t, &corbiev1.MailEvent{}, publisher.messages[0])
}

func TestDispatcherPublishesLedgerBeforeSMTPTask(t *testing.T) {
	taskID := uuid.New()
	taskData, err := proto.Marshal(&corbiev1.SmtpEgressTask{
		Metadata: &corbiev1.EgressMetadata{TaskId: taskID.String()},
	})
	require.NoError(t, err)
	eventData, err := proto.Marshal(&corbiev1.MailEvent{EventId: uuid.New().String()})
	require.NoError(t, err)
	store := &testStore{row: db.SmtpGeneratedTaskOutbox{
		ID:                 taskID,
		TaskID:             taskID,
		Subject:            "smtp.egress.pool.test",
		TaskPayload:        taskData,
		LedgerEventPayload: eventData,
		AttemptCount:       1,
	}}
	publisher := &testPublisher{err: errors.New("unavailable"), failAt: 2}
	dispatcher := &Dispatcher{Owner: "smtp-mta", Store: store, Publisher: publisher}

	processed, err := dispatcher.ProcessNext(t.Context())
	require.Error(t, err)
	assert.True(t, processed)
	assert.EqualValues(t, 1, store.retried)
	require.Len(t, publisher.messages, 1)
	assert.IsType(t, &corbiev1.MailEvent{}, publisher.messages[0])
}

func TestDispatcherReturnsIdle(t *testing.T) {
	dispatcher := &Dispatcher{Owner: "smtp-egress", Store: &testStore{claimErr: pgx.ErrNoRows}, Publisher: &testPublisher{}}
	processed, err := dispatcher.ProcessNext(t.Context())
	require.NoError(t, err)
	assert.False(t, processed)
}

func TestDispatcherPublishesInTheTraceThatWroteTheRow(t *testing.T) {
	previousPropagator := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(previousPropagator) })
	writer := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID(uuid.New()), SpanID: trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8}, TraceFlags: trace.FlagsSampled,
	})
	traceparent := telemetry.Traceparent(trace.ContextWithSpanContext(context.Background(), writer))
	require.NotEmpty(t, traceparent)

	event := &corbiev1.MailEvent{EventId: uuid.New().String()}
	eventData, err := proto.Marshal(event)
	require.NoError(t, err)
	store := &testStore{row: db.SmtpGeneratedTaskOutbox{
		ID: uuid.New(), TaskID: uuid.New(), LedgerEventPayload: eventData, AttemptCount: 1, Traceparent: traceparent,
	}}
	publisher := &testPublisher{}
	dispatcher := &Dispatcher{Owner: "smtp-mta", Store: store, Publisher: publisher}

	processed, err := dispatcher.ProcessNext(t.Context())
	require.NoError(t, err)
	assert.True(t, processed)
	assert.Equal(t, []trace.TraceID{writer.TraceID()}, publisher.traces)
}
