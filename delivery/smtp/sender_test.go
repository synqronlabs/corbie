// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/delivery"
	"corbie.sh/store/spool"
)

// taskMsg is a fetched task; it records what the sender does with it.
type taskMsg struct {
	jetstream.Msg
	data      []byte
	delivered uint64
	mu        sync.Mutex
	actions   []string
}

func (m *taskMsg) Data() []byte    { return m.data }
func (m *taskMsg) Subject() string { return "egress.pool.test" }
func (m *taskMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{NumDelivered: m.delivered}, nil
}
func (m *taskMsg) record(action string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.actions = append(m.actions, action)
	return nil
}
func (m *taskMsg) Ack() error { return m.record("ack") }
func (m *taskMsg) NakWithDelay(delay time.Duration) error {
	return m.record("nak, redeliver in " + delay.String())
}
func (m *taskMsg) Term() error       { return m.record("term") }
func (m *taskMsg) InProgress() error { return nil }

type outcomeRecorder struct {
	mu       sync.Mutex
	subjects []string
	outcomes []*events.DeliveryOutcome
	failures int
}

func (r *outcomeRecorder) Publish(_ context.Context, subject string, msg proto.Message, opts ...messaging.PublishOption) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failures > 0 {
		r.failures--
		return errors.New("bus unavailable")
	}
	outcome, ok := msg.(*events.DeliveryOutcome)
	if !ok {
		return nil
	}
	r.subjects = append(r.subjects, subject)
	r.outcomes = append(r.outcomes, outcome)
	_ = opts
	return nil
}

type fixedHolds map[string]*events.TenantHolds

func (h fixedHolds) Holds(_ context.Context, tenantID string) (*events.TenantHolds, error) {
	if holds, ok := h[tenantID]; ok && holds == nil {
		return nil, errors.New("holds unavailable")
	}
	return h[tenantID], nil
}

type fixedSuppression struct {
	cause    events.SuppressionCause
	reason   string
	feedback uint64
	err      error
	calls    int
}

func (s *fixedSuppression) Lookup(context.Context, uuid.UUID, string) (events.SuppressionCause, string, uint64, error) {
	s.calls++
	return s.cause, s.reason, s.feedback, s.err
}

type memorySpool map[string][]byte

func (m memorySpool) Get(_ context.Context, key string, w io.Writer) (spool.Object, error) {
	raw, ok := m[key]
	if !ok {
		return spool.Object{}, spool.ErrNotFound
	}
	if _, err := w.Write(raw); err != nil {
		return spool.Object{}, err
	}
	sum := sha256.Sum256(raw)
	return spool.Object{Key: key, Size: int64(len(raw)), SHA256: sum[:]}, nil
}

type recordedTransport struct {
	result  DeliveryResult
	sent    []string
	sources []DeliverySource
}

func (t *recordedTransport) Deliver(_ context.Context, _ *events.SmtpEgressTask, msg Message, source DeliverySource) DeliveryResult {
	data, err := SignedReader(msg.Headers, msg.Body)
	if err != nil {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonUnreadableMessage}
	}
	raw, _ := io.ReadAll(data)
	t.sent = append(t.sent, string(raw))
	t.sources = append(t.sources, source)
	return t.result
}

const testMessage = "Subject: hello\r\n\r\nbody\r\n"

const testSourceIP = "192.0.2.1"

// testSource is a reserved sending IP; it records how its delivery ended.
type testSource struct {
	released, refunded bool
}

func (s *testSource) DeliverySource() DeliverySource {
	return DeliverySource{PublicAddress: testSourceIP, BindAddress: testSourceIP}
}

func (s *testSource) Release(refund bool) { s.released, s.refunded = true, refund }

type deliverFixture struct {
	sender      *Sender
	transport   *recordedTransport
	outcomes    *outcomeRecorder
	holds       fixedHolds
	suppression *fixedSuppression
	spool       memorySpool
	agentID     uuid.UUID
	poolID      uuid.UUID
	scratch     string
}

func newDeliverFixture(t *testing.T) *deliverFixture {
	t.Helper()
	f := &deliverFixture{
		transport:   &recordedTransport{result: DeliveryResult{Status: DeliveryStatusDelivered, SMTPCode: 250, Reason: ReasonDelivered, TLS: true}},
		outcomes:    &outcomeRecorder{},
		holds:       fixedHolds{},
		suppression: &fixedSuppression{},
		spool:       memorySpool{},
		agentID:     uuid.New(),
		poolID:      uuid.New(),
		scratch:     t.TempDir(),
	}
	retrier := NewRetrier(delivery.NewRetryPolicy(config.SMTPEgressRetry{
		Attempt1MinSeconds: 60, Attempt1MaxSeconds: 60, Attempt2MinSeconds: 60, Attempt2MaxSeconds: 60,
		Attempt3MinSeconds: 60, Attempt3MaxSeconds: 60, Attempt4MinSeconds: 60, Attempt4MaxSeconds: 60,
		Attempt5MinSeconds: 60, Attempt5MaxSeconds: 60,
	}))
	sender, err := NewSender(SenderConfig{AgentID: f.agentID.String(), OutcomeSubject: messaging.OutcomeSubject(f.agentID), ScratchDir: f.scratch}, SenderDeps{
		Transport: f.transport, Retrier: retrier, Holds: f.holds, Suppression: f.suppression, Messages: f.spool, Outcomes: f.outcomes,
	})
	require.NoError(t, err)
	f.sender = sender
	return f
}

func (f *deliverFixture) task(t *testing.T) *events.SmtpEgressTask {
	t.Helper()
	tenantID := uuid.New().String()
	key := tenantID + "/2027-01-05/" + uuid.New().String()
	f.spool[key] = []byte(testMessage)
	sum := sha256.Sum256([]byte(testMessage))
	return &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{
			TaskId: uuid.New().String(), TenantId: tenantID, ListenerId: uuid.New().String(), AcceptedAtUtc: time.Now().Unix(),
		},
		Payload: &events.Payload{
			SpoolKey: key, SizeBytes: int64(len(testMessage)), Sha256: sum[:],
			Envelope: &events.Envelope{MailFrom: "sender@example.com", RcptTo: []*events.Recipient{{Address: "bob@remote.example"}}},
		},
		DeliveryTarget: &events.SmtpDeliveryTarget{Target: &events.SmtpDeliveryTarget_DirectMx{DirectMx: &events.DirectMxDelivery{}}},
		HeaderBlock:    []byte("Message-ID: <one@example.com>\r\n"),
	}
}

// handle runs one attempt of task from a fresh source, returning the message and the source.
func (f *deliverFixture) handle(t *testing.T, task *events.SmtpEgressTask, delivered uint64) (*taskMsg, *testSource) {
	t.Helper()
	data, err := proto.Marshal(task)
	require.NoError(t, err)
	msg := &taskMsg{data: data, delivered: delivered}
	source := &testSource{}
	f.sender.Handle(t.Context(), f.poolID.String(), source, msg)
	require.True(t, source.released)
	return msg, source
}

func (f *deliverFixture) onlyOutcome(t *testing.T) *events.DeliveryOutcome {
	t.Helper()
	require.Len(t, f.outcomes.outcomes, 1)
	assert.Equal(t, messaging.OutcomeSubject(f.agentID), f.outcomes.subjects[0])
	return f.outcomes.outcomes[0]
}

func TestHandleDoesNotChargeARelayTaskToTheSource(t *testing.T) {
	f := newDeliverFixture(t)
	task := f.task(t)
	task.DeliveryTarget = &events.SmtpDeliveryTarget{Target: &events.SmtpDeliveryTarget_SmarthostRelay{
		SmarthostRelay: &events.SmarthostRelayDelivery{RelayRef: "relay-primary"}}}

	msg, source := f.handle(t, task, 1)

	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_DELIVERED, f.onlyOutcome(t).GetResult())
	assert.Equal(t, []string{"ack"}, msg.actions)
	assert.True(t, source.released)
	assert.True(t, source.refunded, "a smarthost judges the relay's credentials, not the IP, so the send is not counted")
}

func TestHandleDeliversThenPublishesTheOutcomeThenAcknowledges(t *testing.T) {
	f := newDeliverFixture(t)
	task := f.task(t)

	msg, source := f.handle(t, task, 1)

	require.Equal(t, []string{"Message-ID: <one@example.com>\r\n" + testMessage}, f.transport.sent, "the header block, then the stored message")
	assert.Equal(t, DeliverySource{PublicAddress: testSourceIP, BindAddress: testSourceIP}, f.transport.sources[0])
	outcome := f.onlyOutcome(t)
	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_DELIVERED, outcome.GetResult())
	assert.True(t, outcome.GetAttempted())
	assert.Equal(t, uint32(1), outcome.GetAttempt())
	assert.Equal(t, f.agentID.String(), outcome.GetAgentId())
	assert.Equal(t, f.poolID.String(), outcome.GetPoolId())
	assert.Equal(t, testSourceIP, outcome.GetSourceIp())
	assert.True(t, outcome.GetTls())
	rendered := sha256.Sum256([]byte("Message-ID: <one@example.com>\r\n" + testMessage))
	assert.Equal(t, rendered[:], outcome.GetRenderedSha256())
	assert.Equal(t, []string{"ack"}, msg.actions)
	assert.False(t, source.refunded, "a delivery a server answered spends the send")
	entries, err := os.ReadDir(f.scratch)
	require.NoError(t, err)
	assert.Empty(t, entries, "the scratch copy is removed")
}

func TestHandleDefersWithTheRetryDelay(t *testing.T) {
	f := newDeliverFixture(t)
	f.transport.result = DeliveryResult{Status: DeliveryStatusDeferred, SMTPCode: 451, EnhancedCode: "4.7.1",
		RemoteHost: "mx.remote.example", Reason: ReasonSMTPTransient}

	msg, _ := f.handle(t, f.task(t), 1)

	outcome := f.onlyOutcome(t)
	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_DEFERRED, outcome.GetResult())
	assert.Equal(t, uint32(451), outcome.GetSmtpStatusCode())
	assert.Positive(t, outcome.GetNextAttemptAtUnixMs())
	assert.Equal(t, []string{"nak, redeliver in 30m0s"}, msg.actions, "a 4.7.x reply waits at least half an hour")
}

func TestHandleRefundsAnAttemptNoServerAnswered(t *testing.T) {
	f := newDeliverFixture(t)
	f.transport.result = DeliveryResult{Status: DeliveryStatusDeferred, Reason: ReasonConnectFailure}

	_, source := f.handle(t, f.task(t), 1)

	assert.True(t, source.refunded)
}

func TestHandleAcknowledgesAHeldWorkspaceAsSuppressed(t *testing.T) {
	for _, test := range []struct {
		holds *events.TenantHolds
		cause events.SuppressionCause
	}{
		{holds: &events.TenantHolds{Access: true}, cause: events.SuppressionCause_SUPPRESSION_CAUSE_ACCESS_HOLD},
		{holds: &events.TenantHolds{Outbound: true}, cause: events.SuppressionCause_SUPPRESSION_CAUSE_OUTBOUND_HOLD},
	} {
		t.Run(test.cause.String(), func(t *testing.T) {
			f := newDeliverFixture(t)
			task := f.task(t)
			f.holds[task.GetMetadata().GetTenantId()] = test.holds

			msg, source := f.handle(t, task, 1)

			assert.Empty(t, f.transport.sent)
			outcome := f.onlyOutcome(t)
			assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_SUPPRESSED, outcome.GetResult())
			assert.Equal(t, test.cause, outcome.GetSuppressionCause())
			assert.False(t, outcome.GetAttempted())
			assert.Empty(t, outcome.GetSourceIp())
			assert.Equal(t, []string{"ack"}, msg.actions, "not retried")
			assert.True(t, source.refunded)
		})
	}
}

func TestHandleDefersWhenHoldsCannotBeRead(t *testing.T) {
	f := newDeliverFixture(t)
	task := f.task(t)
	f.holds[task.GetMetadata().GetTenantId()] = nil

	msg, _ := f.handle(t, task, 1)

	assert.Empty(t, f.transport.sent)
	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_DEFERRED, f.onlyOutcome(t).GetResult())
	assert.Equal(t, []string{"nak, redeliver in 1m0s"}, msg.actions)
}

func TestHandleChecksSuppressionOnEveryAttempt(t *testing.T) {
	f := newDeliverFixture(t)
	f.suppression.cause, f.suppression.reason = events.SuppressionCause_SUPPRESSION_CAUSE_GLOBAL_LIST, "hard_bounce"
	f.suppression.feedback = 4

	msg, _ := f.handle(t, f.task(t), 1)
	assert.Equal(t, 1, f.suppression.calls)
	assert.Empty(t, f.transport.sent, "a suppressed recipient is not sent to")
	outcome := f.outcomes.outcomes[0]
	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_SUPPRESSED, outcome.GetResult())
	assert.Equal(t, events.SuppressionCause_SUPPRESSION_CAUSE_GLOBAL_LIST, outcome.GetSuppressionCause())
	assert.Equal(t, uint64(4), outcome.GetSuppressionFeedbackCount())
	assert.Equal(t, "hard_bounce", outcome.GetDiagnostic())
	assert.Equal(t, []string{"ack"}, msg.actions)
}

func TestHandleDefersWhenSuppressionCannotBeChecked(t *testing.T) {
	f := newDeliverFixture(t)
	f.suppression.err = errors.New("bus unavailable")

	msg, _ := f.handle(t, f.task(t), 3)

	assert.Empty(t, f.transport.sent)
	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_DEFERRED, f.onlyOutcome(t).GetResult())
	assert.Equal(t, []string{"nak, redeliver in 1m0s"}, msg.actions)
}

func TestHandleNeverSuppressesMailReturnedToASender(t *testing.T) {
	f := newDeliverFixture(t)
	f.suppression.cause = events.SuppressionCause_SUPPRESSION_CAUSE_GLOBAL_LIST
	task := f.task(t)
	task.Metadata.RoutingDecision = &events.RoutingDecision{TerminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN}

	f.handle(t, task, 2)

	assert.Zero(t, f.suppression.calls)
	assert.Len(t, f.transport.sent, 1)
}

func TestHandleFailsATaskWhoseMessageIsGoneOrCorrupt(t *testing.T) {
	f := newDeliverFixture(t)
	gone := f.task(t)
	delete(f.spool, gone.GetPayload().GetSpoolKey())
	corrupt := f.task(t)
	corrupt.Payload.Sha256 = []byte{1}

	for _, task := range []*events.SmtpEgressTask{gone, corrupt} {
		msg, _ := f.handle(t, task, 1)
		assert.Equal(t, []string{"ack"}, msg.actions)
	}

	assert.Empty(t, f.transport.sent)
	require.Len(t, f.outcomes.outcomes, 2)
	for _, outcome := range f.outcomes.outcomes {
		assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_FAILED, outcome.GetResult())
		assert.Equal(t, string(ReasonUnreadableMessage), outcome.GetReason())
	}
}

func TestHandleExpiresATaskPastItsLifetime(t *testing.T) {
	f := newDeliverFixture(t)
	task := f.task(t)
	task.Metadata.AcceptedAtUtc = time.Now().Add(-25 * time.Hour).Unix()

	msg, _ := f.handle(t, task, 7)

	assert.Empty(t, f.transport.sent)
	outcome := f.onlyOutcome(t)
	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_EXPIRED, outcome.GetResult())
	assert.Equal(t, "5.4.7", outcome.GetEnhancedStatusCode())
	assert.Equal(t, []string{"ack"}, msg.actions)
}

func TestHandleTerminatesATaskItCannotDecode(t *testing.T) {
	f := newDeliverFixture(t)
	msg := &taskMsg{data: []byte{0xff, 0xff}, delivered: 1}

	f.sender.Handle(t.Context(), f.poolID.String(), &testSource{}, msg)

	assert.Equal(t, []string{"term"}, msg.actions)
	assert.Empty(t, f.outcomes.outcomes)
}

func TestHandleRetriesTheOutcomeBeforeAcknowledging(t *testing.T) {
	f := newDeliverFixture(t)
	f.outcomes.failures = 2

	msg, _ := f.handle(t, f.task(t), 1)

	assert.Len(t, f.outcomes.outcomes, 1)
	assert.Equal(t, []string{"ack"}, msg.actions)
}

func TestHandleLeavesTheTaskWhenItsOutcomeCannotBePublished(t *testing.T) {
	f := newDeliverFixture(t)
	f.outcomes.failures = 1 << 30
	task := f.task(t)
	data, err := proto.Marshal(task)
	require.NoError(t, err)
	msg := &taskMsg{data: data, delivered: 1}
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()

	f.sender.Handle(ctx, f.poolID.String(), &testSource{}, msg)

	assert.Empty(t, msg.actions, "the task is neither acknowledged nor retried, so it is delivered again")
}
