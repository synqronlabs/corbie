// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"errors"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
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

	first := submissionMessageRef(tenantID, listenerID, "<client@example.test>", uuid.New().String())
	second := submissionMessageRef(tenantID, listenerID, "<client@example.test>", uuid.New().String())

	assert.Equal(t, first, second)
	_, err := uuid.Parse(first)
	require.NoError(t, err)
}

func TestSubmissionMessageRefFallsBackToTransactionReference(t *testing.T) {
	transactionRef := uuid.New().String()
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

	tasks, err := newEgressTaskPublisher(publisher, resolver, nil).acceptTasks(
		context.Background(), []*events.SmtpEgressTask{task}, delivery, "transactional", "message-a",
	)

	require.Error(t, err)
	require.ErrorContains(t, err, "is not active")
	assert.Empty(t, tasks)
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

	tasks, err := newEgressTaskPublisher(publisher, resolver, nil).acceptTasks(
		context.Background(), []*events.SmtpEgressTask{task}, delivery, "transactional", "message-a",
	)

	require.Error(t, err)
	require.ErrorContains(t, err, "verify dedicated pool")
	assert.Empty(t, tasks)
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

	tasks, err := newEgressTaskPublisher(publisher, resolver, nil).acceptTasks(
		context.Background(), []*events.SmtpEgressTask{task}, delivery, "transactional", "message-a",
	)

	require.Error(t, err)
	require.ErrorContains(t, err, "is not leased to task tenant")
	assert.Empty(t, tasks)
	assert.Empty(t, publisher.subjects)
}

func TestSmarthostRelayPublicationWithPoolUsesPoolSubject(t *testing.T) {
	tenantID := uuid.New()
	poolID := uuid.New()
	publisher := &recordingSubmissionPublisher{}
	resolver := &staticPublicationPoolResolver{status: "active"}
	task := submissionDedupeTask("task-a", "user@example.test")
	task.Metadata.TenantId = tenantID.String()
	task.Metadata.AcceptedAtUtc = time.Now().UTC().Unix()
	delivery := &smtpDelivery{
		terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY,
		relayRef:           "default",
		poolID:             poolID.String(),
	}

	tasks, err := newEgressTaskPublisher(publisher, resolver, nil).acceptTasks(
		context.Background(), []*events.SmtpEgressTask{task}, delivery, "transactional", "message-a",
	)

	require.NoError(t, err)
	require.Len(t, tasks, 1)
	assert.Equal(t, messaging.SMTPEgressSubjectPrefix+poolID.String(), tasks[0].Subject)
	assert.Nil(t, tasks[0].Outbound, "a pool-bound relay does not choose a pool")
}

func TestSmarthostRelayPublicationWithoutPoolGoesToARelayPool(t *testing.T) {
	publisher := &recordingSubmissionPublisher{}
	task := submissionDedupeTask("task-a", "user@example.test")
	task.Metadata.AcceptedAtUtc = time.Now().UTC().Unix()
	delivery := &smtpDelivery{
		terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY,
		relayRef:           "default",
	}

	tasks, err := newEgressTaskPublisher(publisher, nil, nil).acceptTasks(
		context.Background(), []*events.SmtpEgressTask{task}, delivery, "transactional", "message-a",
	)

	require.NoError(t, err)
	require.Len(t, tasks, 1)
	assert.Empty(t, tasks[0].Subject, "accept chooses the pool")
	assert.Equal(t, &accept.Outbound{StreamType: "relay", Recipient: "user@example.test"}, tasks[0].Outbound)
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
	if r.lease.TenantID == uuid.Nil() && r.lease.PoolID == uuid.Nil() {
		return db.DedicatedIpLease{TenantID: arg.TenantID, PoolID: arg.PoolID}, nil
	}
	return r.lease, nil
}

func (r *staticPublicationPoolResolver) ListIPPoolsByStreamType(context.Context, string) ([]db.ListIPPoolsByStreamTypeRow, error) {
	return nil, nil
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

func TestSharedDeliverTasksAskAcceptForSharedPools(t *testing.T) {
	task := submissionDedupeTask("task-a", "user@example.test")
	delivery := &smtpDelivery{terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER, sharedPools: true}

	tasks, err := newEgressTaskPublisher(&recordingSubmissionPublisher{}, nil, nil).acceptTasks(
		context.Background(), []*events.SmtpEgressTask{task}, delivery, "transactional", "message-a",
	)

	require.NoError(t, err)
	require.Len(t, tasks, 1)
	assert.Equal(t, &accept.Outbound{StreamType: "transactional", Recipient: "user@example.test", SharedPools: true}, tasks[0].Outbound)
}

func TestDeliverTasksLetAcceptChooseAPoolPerRecipient(t *testing.T) {
	task := submissionDedupeTask("task-a", "user@example.test")
	delivery := &smtpDelivery{terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER}

	tasks, err := newEgressTaskPublisher(&recordingSubmissionPublisher{}, nil, nil).acceptTasks(
		context.Background(), []*events.SmtpEgressTask{task}, delivery, "transactional", "message-a",
	)

	require.NoError(t, err)
	require.Len(t, tasks, 1)
	assert.Empty(t, tasks[0].Subject)
	assert.Equal(t, &accept.Outbound{StreamType: "transactional", Recipient: "user@example.test"}, tasks[0].Outbound)
	assert.Equal(t, submissionPublishDedupeID("message-a", task), tasks[0].DedupeID)
}
