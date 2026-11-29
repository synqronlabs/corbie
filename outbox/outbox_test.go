package outbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	events "corbie.sh/api/proto/gen/corbie/v1"
	ledger "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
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
	err      error
	failAt   int
	calls    int
}

func (p *testPublisher) Publish(_ context.Context, _ string, message protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
	p.calls++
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
	task := &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{TaskId: taskID.String(), TenantId: uuid.NewString(), ListenerId: uuid.NewString(), AcceptedAtUtc: originatedAt.Unix(), TaskOriginatedAtUnixMs: &originatedAtUnixMS, MailDirection: events.MailDirection_MAIL_DIRECTION_INBOUND, MailStreamType: events.MailStreamType_MAIL_STREAM_TYPE_SYSTEM, RoutingDecision: &events.RoutingDecision{TerminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN}},
		Payload:  &events.Payload{SpoolPath: path, SizeBytes: 48, Envelope: &events.Envelope{MailFrom: "<>", RcptTo: []*events.Recipient{{Address: "sender@example.net"}}}},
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
	task := &events.SmtpEgressTask{Metadata: &events.EgressMetadata{TaskId: uuid.NewString()}}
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
	event := &ledger.MailEvent{EventId: uuid.NewString()}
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
	assert.IsType(t, &ledger.MailEvent{}, publisher.messages[0])
}

func TestDispatcherPublishesLedgerBeforeSMTPTask(t *testing.T) {
	taskID := uuid.New()
	taskData, err := proto.Marshal(&events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{TaskId: taskID.String()},
	})
	require.NoError(t, err)
	eventData, err := proto.Marshal(&ledger.MailEvent{EventId: uuid.NewString()})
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
	assert.IsType(t, &ledger.MailEvent{}, publisher.messages[0])
}

func TestDispatcherReturnsIdle(t *testing.T) {
	dispatcher := &Dispatcher{Owner: "smtp-egress", Store: &testStore{claimErr: pgx.ErrNoRows}, Publisher: &testPublisher{}}
	processed, err := dispatcher.ProcessNext(t.Context())
	require.NoError(t, err)
	assert.False(t, processed)
}
