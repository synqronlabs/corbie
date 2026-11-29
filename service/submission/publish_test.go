package submission

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	db "corbie.sh/store/postgres/gen"
)

func TestSubmissionPublishDedupeIDUsesSourceMessageIDNotTaskID(t *testing.T) {
	first := submissionDedupeTask("task-a", "user@example.test")
	second := submissionDedupeTask("task-b", "user@example.test")

	firstID := submissionPublishDedupeID("<client-message@example.test>", first)
	secondID := submissionPublishDedupeID("<client-message@example.test>", second)

	assert.Equal(t, firstID, secondID)
}

func TestSubmissionPublishDedupeIDSeparatesRecipients(t *testing.T) {
	first := submissionDedupeTask("task-a", "first@example.test")
	second := submissionDedupeTask("task-b", "second@example.test")

	firstID := submissionPublishDedupeID("<client-message@example.test>", first)
	secondID := submissionPublishDedupeID("<client-message@example.test>", second)

	assert.NotEqual(t, firstID, secondID)
}

func TestSubmissionDedupeSourceUsesClientMessageID(t *testing.T) {
	assert.Equal(t, "<client@example.test>", submissionDedupeSource(" <client@example.test> ", "transaction-ref"))
}

func TestSubmissionDedupeSourceFallsBackToTransactionReference(t *testing.T) {
	assert.Equal(t, "transaction-ref", submissionDedupeSource("", " transaction-ref "))
}

func TestSubmissionMessageRefIsStableForClientMessageID(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()

	first := submissionMessageRef(tenantID, listenerID, "<client@example.test>", uuid.NewString())
	second := submissionMessageRef(tenantID, listenerID, "<client@example.test>", uuid.NewString())

	assert.Equal(t, first, second)
	_, err := uuid.Parse(first)
	require.NoError(t, err)
}

func TestSubmissionMessageRefFallsBackToTransactionReference(t *testing.T) {
	transactionRef := uuid.NewString()
	assert.Equal(t, transactionRef, submissionMessageRef(uuid.New(), uuid.New(), "", transactionRef))
}

func TestSubmissionWithoutClientMessageIDDoesNotDeduplicateAcrossTransactions(t *testing.T) {
	task := submissionDedupeTask("task-a", "user@example.test")

	firstID := submissionPublishDedupeID(submissionDedupeSource("", "transaction-a"), task)
	secondID := submissionPublishDedupeID(submissionDedupeSource("", "transaction-b"), task)

	assert.NotEqual(t, firstID, secondID)
}

func TestSubmissionPublishDedupeIDSeparatesListeners(t *testing.T) {
	first := submissionDedupeTask("task-a", "user@example.test")
	second := submissionDedupeTask("task-b", "user@example.test")
	second.Metadata.ListenerId = "listener-b"

	firstID := submissionPublishDedupeID("<client-message@example.test>", first)
	secondID := submissionPublishDedupeID("<client-message@example.test>", second)

	assert.NotEqual(t, firstID, secondID)
}

func TestSubmissionPublishDedupeIDSeparatesTenants(t *testing.T) {
	first := submissionDedupeTask("task-a", "user@example.test")
	second := submissionDedupeTask("task-b", "user@example.test")
	second.Metadata.TenantId = "tenant-b"

	firstID := submissionPublishDedupeID("<client-message@example.test>", first)
	secondID := submissionPublishDedupeID("<client-message@example.test>", second)

	assert.NotEqual(t, firstID, secondID)
}

func TestSubmissionPublishDedupeIDIgnoresRoutingChanges(t *testing.T) {
	first := submissionDedupeTask("task-a", "user@example.test")
	second := submissionDedupeTask("task-b", "user@example.test")
	second.Metadata.RoutingDecision.TerminalAction = events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER

	firstID := submissionPublishDedupeID("<client-message@example.test>", first)
	secondID := submissionPublishDedupeID("<client-message@example.test>", second)

	assert.Equal(t, firstID, secondID)
}

func TestDedicatedPoolPublicationRequiresActiveLifecycle(t *testing.T) {
	poolID := uuid.New()
	publisher := &recordingSubmissionPublisher{}
	resolver := &staticPublicationPoolResolver{status: "draining"}
	task := submissionDedupeTask("task-a", "user@example.test")
	delivery := &smtpDelivery{
		terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER_DEDICATED,
		poolID:             poolID.String(),
	}

	published, err := newEgressTaskPublisher(publisher, resolver).publish(
		context.Background(), []*events.SmtpEgressTask{task}, delivery, "transactional", "message-a",
	)

	require.Error(t, err)
	require.ErrorContains(t, err, "is not active")
	assert.Zero(t, published)
	assert.Empty(t, publisher.subjects)
}

func TestDedicatedPoolPublicationRequiresCurrentTenantLease(t *testing.T) {
	tenantID := uuid.New()
	poolID := uuid.New()
	publisher := &recordingSubmissionPublisher{}
	resolver := &staticPublicationPoolResolver{status: "active", leaseErr: errors.New("lease not found")}
	task := submissionDedupeTask("task-a", "user@example.test")
	task.Metadata.TenantId = tenantID.String()
	delivery := &smtpDelivery{
		terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER_DEDICATED,
		poolID:             poolID.String(),
	}

	published, err := newEgressTaskPublisher(publisher, resolver).publish(
		context.Background(), []*events.SmtpEgressTask{task}, delivery, "transactional", "message-a",
	)

	require.Error(t, err)
	require.ErrorContains(t, err, "verify dedicated pool")
	assert.Zero(t, published)
	assert.Empty(t, publisher.subjects)
}

func TestDedicatedPoolPublicationRejectsReassignedLease(t *testing.T) {
	tenantID := uuid.New()
	poolID := uuid.New()
	publisher := &recordingSubmissionPublisher{}
	resolver := &staticPublicationPoolResolver{
		status: "active",
		lease:  db.DedicatedIpLease{TenantID: uuid.New(), PoolID: poolID},
	}
	task := submissionDedupeTask("task-a", "user@example.test")
	task.Metadata.TenantId = tenantID.String()
	delivery := &smtpDelivery{
		terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER_DEDICATED,
		poolID:             poolID.String(),
	}

	published, err := newEgressTaskPublisher(publisher, resolver).publish(
		context.Background(), []*events.SmtpEgressTask{task}, delivery, "transactional", "message-a",
	)

	require.Error(t, err)
	require.ErrorContains(t, err, "is not leased to task tenant")
	assert.Zero(t, published)
	assert.Empty(t, publisher.subjects)
}

func TestSmarthostRelayPublicationWithPoolUsesPoolSubject(t *testing.T) {
	tenantID := uuid.New()
	poolID := uuid.New()
	publisher := &recordingSubmissionPublisher{}
	resolver := &staticPublicationPoolResolver{status: "active"}
	task := withSubmissionSpool(t, submissionDedupeTask("task-a", "user@example.test"))
	task.Metadata.TenantId = tenantID.String()
	task.Metadata.AcceptedAtUtc = time.Now().UTC().Unix()
	delivery := &smtpDelivery{
		terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY,
		relayRef:           "default",
		poolID:             poolID.String(),
	}

	published, err := newEgressTaskPublisher(publisher, resolver).publish(
		context.Background(), []*events.SmtpEgressTask{task}, delivery, "transactional", "message-a",
	)

	require.NoError(t, err)
	assert.Equal(t, 1, published)
	require.Len(t, publisher.subjects, 1)
	assert.Equal(t, smtpEgressPoolSubjectPrefix+poolID.String(), publisher.subjects[0])
}

func TestSmarthostRelayPublicationWithoutPoolUsesSmarthostSubject(t *testing.T) {
	publisher := &recordingSubmissionPublisher{}
	task := withSubmissionSpool(t, submissionDedupeTask("task-a", "user@example.test"))
	task.Metadata.AcceptedAtUtc = time.Now().UTC().Unix()
	delivery := &smtpDelivery{
		terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY,
		relayRef:           "default",
	}

	published, err := newEgressTaskPublisher(publisher, nil).publish(
		context.Background(), []*events.SmtpEgressTask{task}, delivery, "transactional", "message-a",
	)

	require.NoError(t, err)
	assert.Equal(t, 1, published)
	require.Len(t, publisher.subjects, 1)
	assert.Equal(t, smtpEgressSmarthostSubject, publisher.subjects[0])
}

type staticPublicationPoolResolver struct {
	status   string
	lease    db.DedicatedIpLease
	leaseErr error
}

func (r *staticPublicationPoolResolver) GetIPPool(_ context.Context, poolID uuid.UUID) (db.IpPool, error) {
	return db.IpPool{ID: poolID, Status: r.status}, nil
}

func (r *staticPublicationPoolResolver) GetDedicatedIPLease(_ context.Context, arg db.GetDedicatedIPLeaseParams) (db.DedicatedIpLease, error) {
	if r.leaseErr != nil {
		return db.DedicatedIpLease{}, r.leaseErr
	}
	if r.lease.TenantID == uuid.Nil && r.lease.PoolID == uuid.Nil {
		return db.DedicatedIpLease{TenantID: arg.TenantID, PoolID: arg.PoolID}, nil
	}
	return r.lease, nil
}

func (r *staticPublicationPoolResolver) ListIPPoolsByStreamType(context.Context, string) ([]db.IpPool, error) {
	return nil, nil
}

func withSubmissionSpool(t *testing.T, task *events.SmtpEgressTask) *events.SmtpEgressTask {
	t.Helper()
	message := []byte("Subject: test\r\n\r\nx")
	path := filepath.Join(t.TempDir(), "message.eml")
	require.NoError(t, os.WriteFile(path, message, 0o600))
	task.Payload.SpoolKey = path
	task.Payload.SizeBytes = int64(len(message))
	return task
}

func submissionDedupeTask(taskID, recipient string) *events.SmtpEgressTask {
	return &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{
			TaskId:     taskID,
			TenantId:   "tenant-a",
			ListenerId: "listener-a",
			RoutingDecision: &events.RoutingDecision{
				TerminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY,
			},
		},
		Payload: &events.Payload{
			Envelope: &events.Envelope{
				RcptTo: []*events.Recipient{{Address: recipient}},
			},
		},
	}
}

func TestPublishSMTPEgressTaskTreatsDuplicateConflictAsSuccess(t *testing.T) {
	pub := &taskConflictPublisher{}
	publisher := newEgressTaskPublisher(pub, nil)
	spool := filepath.Join(t.TempDir(), "message.eml")
	require.NoError(t, os.WriteFile(spool, []byte("Subject: test\r\n\r\nhello"), 0o600))
	task := &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{
			TaskId:          uuid.NewString(),
			TenantId:        uuid.NewString(),
			ListenerId:      uuid.NewString(),
			AcceptedAtUtc:   time.Now().Unix(),
			MailDirection:   events.MailDirection_MAIL_DIRECTION_OUTBOUND,
			MailStreamType:  events.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
			RoutingDecision: &events.RoutingDecision{TerminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY},
		},
		Payload: &events.Payload{
			SizeBytes: 25,
			SpoolKey:  spool,
			Envelope: &events.Envelope{
				MailFrom: "sender@example.test",
				RcptTo:   []*events.Recipient{{Address: "rcpt@example.test"}},
			},
		},
	}

	err := publisher.publishSMTPEgressTask(context.Background(), smtpEgressSmarthostSubject, task, "source-message")

	require.NoError(t, err)
	assert.Equal(t, []string{smtpEgressSmarthostSubject, config.DefaultLedgerWriterSubject}, pub.subjects)
}

// taskConflictPublisher accepts ledger publishes and reports the JetStream
// duplicate-message conflict for egress task publishes.
type taskConflictPublisher struct {
	subjects []string
}

func (p *taskConflictPublisher) Publish(_ context.Context, subject string, _ proto.Message, _ ...messaging.PublishOption) error {
	p.subjects = append(p.subjects, subject)
	if subject == config.DefaultLedgerWriterSubject {
		return nil
	}
	return &jetstream.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"}
}
