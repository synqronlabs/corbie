// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package outcomes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	mailnotify "corbie.sh/notify"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/delivery/smtp"
	"corbie.sh/store/spool"
)

type recordedLedger struct {
	events []*events.MailEvent
	err    error
}

func (l *recordedLedger) Publish(_ context.Context, _ string, msg proto.Message, _ ...messaging.PublishOption) error {
	if l.err != nil {
		return l.err
	}
	l.events = append(l.events, msg.(*events.MailEvent))
	return nil
}

type recordedNotification struct {
	status string
	body   StatusEvent
}

type recordedNotifier struct {
	sent []recordedNotification
	err  error
}

func (n *recordedNotifier) PublishAttempt(_ context.Context, attempt mailnotify.Attempt, body []byte) error {
	status := attempt.Status
	var event StatusEvent
	if err := json.Unmarshal(body, &event); err != nil {
		return err
	}
	n.sent = append(n.sent, recordedNotification{status: status, body: event})
	return n.err
}

func newTestService(t *testing.T, ledger *recordedLedger, notifier *recordedNotifier, dsn *DSNReturner) *Service {
	t.Helper()
	opts := Options{Ledger: ledger, DSN: dsn}
	if notifier != nil {
		opts.Notifications = notifier
	}
	svc, err := New(opts)
	require.NoError(t, err)
	return svc
}

func testOutcome(result events.DeliveryResult) *events.DeliveryOutcome {
	taskID := uuid.New().String()
	return &events.DeliveryOutcome{
		OutcomeId:        smtp.OutcomeID(taskID, 2),
		OccurredAtUnixMs: time.Unix(1_800_000_000, 0).UnixMilli(),
		Metadata: &events.EgressMetadata{
			TaskId: taskID, TenantId: uuid.New().String(), ListenerId: uuid.New().String(), AcceptedAtUtc: 1_799_999_000,
			MailDirection: events.MailDirection_MAIL_DIRECTION_OUTBOUND,
		},
		Payload: &events.Payload{
			SpoolKey: "tenant/2027-01-15/message", SizeBytes: 10,
			Envelope: &events.Envelope{MailFrom: "sender@example.com", RcptTo: []*events.Recipient{{Address: "bob@remote.example"}}},
		},
		Recipient: "bob@remote.example",
		Result:    result,
		Attempt:   2,
		AgentId:   "agent-1",
		SourceIp:  "192.0.2.1",
	}
}

func eventTypes(ledger *recordedLedger) []events.MailEventType {
	types := make([]events.MailEventType, 0, len(ledger.events))
	for _, event := range ledger.events {
		types = append(types, event.GetEventType())
	}
	return types
}

func TestHandlePublishesAttemptedThenTheResult(t *testing.T) {
	ledger, notifier := &recordedLedger{}, &recordedNotifier{}
	outcome := testOutcome(events.DeliveryResult_DELIVERY_RESULT_DEFERRED)
	outcome.Attempted = true
	outcome.SmtpStatusCode, outcome.EnhancedStatusCode, outcome.Diagnostic = 451, "4.2.1", "mailbox busy"
	outcome.RemoteHost, outcome.Reason = "mx.remote.example", "smtp_transient"
	outcome.NextAttemptAtUnixMs = time.Unix(1_800_000_600, 0).UnixMilli()

	require.NoError(t, newTestService(t, ledger, notifier, nil).Handle(t.Context(), outcome, nil))

	assert.Equal(t, []events.MailEventType{
		events.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_ATTEMPTED,
		events.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_DEFERRED,
	}, eventTypes(ledger))
	assert.Zero(t, ledger.events[0].GetSmtpStatusCode())
	assert.Equal(t, uint32(451), ledger.events[1].GetSmtpStatusCode())
	require.Len(t, notifier.sent, 2)
	attempted, deferred := notifier.sent[0].body, notifier.sent[1].body
	assert.Equal(t, StatusAttempted, attempted.Status)
	assert.Equal(t, "192.0.2.1", attempted.SourceIP)
	assert.Empty(t, attempted.RemoteHost)
	assert.Empty(t, attempted.Reason)
	assert.Equal(t, StatusDeferred, deferred.Status)
	assert.Equal(t, "remote.example", deferred.DestinationDomain)
	assert.Equal(t, "mx.remote.example", deferred.RemoteHost)
	assert.Equal(t, "smtp_transient", deferred.Reason)
	assert.Equal(t, "mailbox busy", deferred.RemoteResponse)
	assert.Equal(t, int64(1_800_000_600), deferred.NextRetryAtUTC)
	assert.Equal(t, uint64(2), deferred.Attempt)
}

func TestHandleWithoutAnAttemptPublishesOnlyTheResult(t *testing.T) {
	ledger, notifier := &recordedLedger{}, &recordedNotifier{}
	outcome := testOutcome(events.DeliveryResult_DELIVERY_RESULT_EXPIRED)

	require.NoError(t, newTestService(t, ledger, notifier, nil).Handle(t.Context(), outcome, nil))

	assert.Equal(t, []events.MailEventType{events.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED}, eventTypes(ledger))
	require.Len(t, notifier.sent, 1)
	assert.Equal(t, "task_expired", notifier.sent[0].body.Reason)
}

func TestHandleRecordsTheSuppressionCause(t *testing.T) {
	tests := []struct {
		cause      events.SuppressionCause
		diagnostic string
		feedback   uint64
		scope      string
		reason     string
	}{
		{cause: events.SuppressionCause_SUPPRESSION_CAUSE_GLOBAL_LIST, diagnostic: "hard_bounce", feedback: 3, scope: "global", reason: "hard_bounce"},
		{cause: events.SuppressionCause_SUPPRESSION_CAUSE_TENANT_LIST, diagnostic: "complaint", feedback: 1, scope: "tenant", reason: "complaint"},
		{cause: events.SuppressionCause_SUPPRESSION_CAUSE_ACCESS_HOLD, scope: "tenant", reason: "access_hold"},
		{cause: events.SuppressionCause_SUPPRESSION_CAUSE_OUTBOUND_HOLD, scope: "tenant", reason: "outbound_hold"},
	}
	for _, test := range tests {
		t.Run(test.cause.String(), func(t *testing.T) {
			ledger := &recordedLedger{}
			outcome := testOutcome(events.DeliveryResult_DELIVERY_RESULT_SUPPRESSED)
			outcome.SuppressionCause, outcome.Diagnostic = test.cause, test.diagnostic
			outcome.SuppressionFeedbackCount = test.feedback

			require.NoError(t, newTestService(t, ledger, nil, nil).Handle(t.Context(), outcome, nil))

			require.Len(t, ledger.events, 1)
			assert.Equal(t, events.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED, ledger.events[0].GetEventType())
			assert.Equal(t, test.scope, ledger.events[0].GetSuppressionScope())
			assert.Equal(t, test.reason, ledger.events[0].GetSuppressionReason())
			assert.Equal(t, test.feedback, ledger.events[0].GetSuppressionFeedbackCount())
		})
	}
}

func TestHandleFailsWhenTheLedgerIsUnavailable(t *testing.T) {
	ledger := &recordedLedger{err: errors.New("bus down")}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := newTestService(t, ledger, nil, nil).Handle(ctx, testOutcome(events.DeliveryResult_DELIVERY_RESULT_DELIVERED), nil)

	require.Error(t, err)
}

func TestHandleIgnoresAFailedNotification(t *testing.T) {
	ledger, notifier := &recordedLedger{}, &recordedNotifier{err: errors.New("notify down")}

	require.NoError(t, newTestService(t, ledger, notifier, nil).Handle(t.Context(), testOutcome(events.DeliveryResult_DELIVERY_RESULT_DELIVERED), nil))

	assert.Len(t, ledger.events, 1)
}

func TestHandleRefusesAnOutcomeWithoutItsTask(t *testing.T) {
	err := newTestService(t, &recordedLedger{}, nil, nil).Handle(t.Context(), &events.DeliveryOutcome{OutcomeId: "x"}, nil)
	require.Error(t, err)
}

type recordedAcceptor struct {
	messages []accept.Message
	raws     [][]byte
	tasks    [][]*accept.Task
	err      error
}

func (a *recordedAcceptor) Accept(_ context.Context, msg accept.Message, tasks []*accept.Task) (accept.Result, error) {
	raw, err := os.ReadFile(msg.Path)
	if err != nil {
		return accept.Result{}, err
	}
	a.messages, a.raws, a.tasks = append(a.messages, msg), append(a.raws, raw), append(a.tasks, tasks)
	return accept.Result{}, a.err
}

type storedMessages map[string][]byte

func (m storedMessages) Get(_ context.Context, key string, w io.Writer) (spool.Object, error) {
	raw, ok := m[key]
	if !ok {
		return spool.Object{}, spool.ErrNotFound
	}
	_, err := w.Write(raw)
	return spool.Object{Key: key, Size: int64(len(raw))}, err
}

func inboundFailure(outcome *events.DeliveryOutcome) *events.DeliveryOutcome {
	outcome.Metadata.MailDirection = events.MailDirection_MAIL_DIRECTION_INBOUND
	outcome.InboundFailureContext = &events.InboundFailureContext{
		OriginalMailFrom:   "origin@sender.example",
		ExternalDsnAllowed: true,
		Authorization:      events.InboundDsnAuthorization_INBOUND_DSN_AUTHORIZATION_SPF_MAILFROM,
		SourceAction:       events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY,
	}
	outcome.SmtpStatusCode, outcome.EnhancedStatusCode, outcome.Diagnostic = 550, "5.1.1", "no such user"
	return outcome
}

func TestHandleReturnsALocalDSNThroughTheAcceptPath(t *testing.T) {
	acceptor := &recordedAcceptor{}
	outcome := inboundFailure(testOutcome(events.DeliveryResult_DELIVERY_RESULT_FAILED))
	returner, err := NewDSNReturner(acceptor, storedMessages{outcome.GetPayload().GetSpoolKey(): []byte("Subject: hi\r\n\r\nbody\r\n")},
		"forward.corbie.test", t.TempDir())
	require.NoError(t, err)

	require.NoError(t, newTestService(t, &recordedLedger{}, nil, returner).Handle(t.Context(), outcome, nil))

	require.Len(t, acceptor.tasks, 1)
	require.Len(t, acceptor.tasks[0], 1)
	task := acceptor.tasks[0][0]
	dsnTask := task.Message.(*events.SmtpEgressTask)
	assert.Equal(t, events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PLATFORM_DSN, dsnTask.GetSigningPolicy())
	assert.Equal(t, "<>", dsnTask.GetPayload().GetEnvelope().GetMailFrom())
	assert.Equal(t, "origin@sender.example", dsnTask.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())
	assert.Equal(t, outcome.GetMetadata().GetTaskId(), dsnTask.GetMetadata().GetCorrelationTaskId())
	assert.Equal(t, &accept.Outbound{StreamType: "system", Recipient: "origin@sender.example"}, task.Outbound)
	assert.Equal(t, dsnTask.GetMetadata().GetTaskId(), acceptor.messages[0].MessageID.String())
	assert.Contains(t, string(acceptor.raws[0]), "no such user")
	assert.Contains(t, string(acceptor.raws[0]), "Subject: hi")

	again := &recordedAcceptor{}
	returner.acceptor = again
	require.NoError(t, newTestService(t, &recordedLedger{}, nil, returner).Handle(t.Context(), outcome, nil))
	assert.Equal(t, task.DedupeID, again.tasks[0][0].DedupeID, "a repeated return is the same task")
	assert.Equal(t, dsnTask.GetMetadata().GetTaskId(), again.tasks[0][0].Message.GetMetadata().GetTaskId())
}

func TestHandleRetriesWhenTheDSNIsNotAccepted(t *testing.T) {
	ledger := &recordedLedger{}
	acceptor := &recordedAcceptor{err: errors.New("stream full")}
	returner, err := NewDSNReturner(acceptor, storedMessages{}, "forward.corbie.test", t.TempDir())
	require.NoError(t, err)

	err = newTestService(t, ledger, nil, returner).Handle(t.Context(), inboundFailure(testOutcome(events.DeliveryResult_DELIVERY_RESULT_FAILED)), nil)

	require.Error(t, err)
	assert.Empty(t, ledger.events, "the ledger records the failure only once its DSN is accepted")
}

func TestDSNEligibility(t *testing.T) {
	assert.True(t, dsnEligible(inboundFailure(testOutcome(events.DeliveryResult_DELIVERY_RESULT_FAILED))))
	assert.True(t, dsnEligible(inboundFailure(testOutcome(events.DeliveryResult_DELIVERY_RESULT_EXPIRED))))
	assert.False(t, dsnEligible(inboundFailure(testOutcome(events.DeliveryResult_DELIVERY_RESULT_DEFERRED))))
	assert.False(t, dsnEligible(testOutcome(events.DeliveryResult_DELIVERY_RESULT_FAILED)), "outbound mail")

	notAllowed := inboundFailure(testOutcome(events.DeliveryResult_DELIVERY_RESULT_FAILED))
	notAllowed.InboundFailureContext.ExternalDsnAllowed = false
	assert.False(t, dsnEligible(notAllowed))

	nullSender := inboundFailure(testOutcome(events.DeliveryResult_DELIVERY_RESULT_FAILED))
	nullSender.InboundFailureContext.OriginalMailFrom = "<>"
	assert.False(t, dsnEligible(nullSender))

	delivered := inboundFailure(testOutcome(events.DeliveryResult_DELIVERY_RESULT_FAILED))
	delivered.InboundFailureContext.SourceAction = events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER
	assert.False(t, dsnEligible(delivered))
}

func TestDSNWithoutTheOriginalCarriesTheFailure(t *testing.T) {
	acceptor := &recordedAcceptor{}
	returner, err := NewDSNReturner(acceptor, storedMessages{}, "forward.corbie.test", t.TempDir())
	require.NoError(t, err)

	require.NoError(t, returner.Return(t.Context(), inboundFailure(testOutcome(events.DeliveryResult_DELIVERY_RESULT_FAILED))))

	require.Len(t, acceptor.raws, 1)
	assert.Contains(t, string(acceptor.raws[0]), "5.1.1")
}
