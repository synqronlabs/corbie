// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package edge

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"uuid"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/delivery"
	"corbie.sh/delivery/smtp"
	"corbie.sh/store/objectkey"
	"corbie.sh/store/spool"
	"corbie.sh/testutil"
)

// These run agents against a real NATS server: the pool stream, its shared consumer, SPOOL, the
// key-value buckets, and OUTCOMES. The agents connect with full permissions; the permission table
// is proven by the hub callout's own integration test.

// ackWait replaces the pool consumer's two minutes, so a task an agent dies holding goes to
// another agent within the test.
const ackWait = 2 * time.Second

type edgeBus struct {
	client *messaging.Client
	url    string
	js     jetstream.JetStream
	spool  *spool.Spool
	poolID uuid.UUID
}

func newEdgeBus(t *testing.T) *edgeBus {
	t.Helper()
	ctx := t.Context()
	client, url := testutil.NewNATS(t)
	js := client.JetStream()
	require.NoError(t, client.BootstrapBuckets(ctx))
	require.NoError(t, spool.CreateBucket(ctx, js, spool.BucketConfig{MaxAge: time.Hour, MaxBytes: 64 << 20, Replicas: 1}))
	store, err := spool.Open(ctx, js)
	require.NoError(t, err)
	b := &edgeBus{client: client, url: url, js: js, spool: store}
	b.poolID = b.addPool(t)
	return b
}

// addPool creates a pool stream and its shared consumer.
func (b *edgeBus) addPool(t *testing.T) uuid.UUID {
	t.Helper()
	ctx := t.Context()
	poolID := uuid.New()
	require.NoError(t, b.client.EnsurePoolStream(ctx, poolID))
	consumer := messaging.PoolConsumerConfig()
	consumer.AckWait = ackWait
	stream, err := b.js.Stream(ctx, messaging.PoolStreamName(poolID))
	require.NoError(t, err)
	_, err = stream.CreateOrUpdateConsumer(ctx, consumer)
	require.NoError(t, err)
	return poolID
}

// configure writes an agent's configuration: one active IP in the bus's pool.
func (b *edgeBus) configure(t *testing.T, agentID uuid.UUID, ip string) {
	t.Helper()
	b.configurePools(t, agentID, map[string]uuid.UUID{ip: b.poolID})
}

// configurePools writes an agent's configuration: each active IP in its pool.
func (b *edgeBus) configurePools(t *testing.T, agentID uuid.UUID, pools map[string]uuid.UUID) {
	t.Helper()
	kv, err := b.js.KeyValue(t.Context(), messaging.EdgeAgentsBucket)
	require.NoError(t, err)
	config := &events.EdgeAgentConfig{AgentId: agentID.String(), Generation: 1}
	for ip, poolID := range pools {
		config.Ips = append(config.Ips, &events.AgentIP{
			PublicIp: ip, PoolId: poolID.String(), Status: events.AgentIPStatus_AGENT_IP_STATUS_ACTIVE,
		})
	}
	value, err := proto.Marshal(config)
	require.NoError(t, err)
	_, err = kv.Put(t.Context(), messaging.AgentConfigKey(agentID), value)
	require.NoError(t, err)
}

// publishTask stores a message and publishes its task to the bus's pool.
func (b *edgeBus) publishTask(t *testing.T, tenantID uuid.UUID) *events.SmtpEgressTask {
	t.Helper()
	return b.publishTaskTo(t, b.poolID, tenantID)
}

// publishTaskTo stores a message and publishes its task to a pool.
func (b *edgeBus) publishTaskTo(t *testing.T, poolID, tenantID uuid.UUID) *events.SmtpEgressTask {
	t.Helper()
	return b.publishTaskIn(t, t.Context(), poolID, tenantID)
}

// publishTaskIn stores a message and publishes its task to a pool from ctx, whose trace the task
// carries.
func (b *edgeBus) publishTaskIn(t *testing.T, ctx context.Context, poolID, tenantID uuid.UUID) *events.SmtpEgressTask {
	t.Helper()
	messageID := uuid.New()
	key := objectkey.SpoolKey(tenantID, time.Now(), messageID)
	object, err := b.spool.Put(t.Context(), key, bytes.NewReader([]byte("Subject: hello\r\n\r\nbody\r\n")))
	require.NoError(t, err)
	task := &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{
			TaskId: uuid.New().String(), TenantId: tenantID.String(), ListenerId: uuid.New().String(), AcceptedAtUtc: time.Now().Unix(),
		},
		Payload: &events.Payload{
			SpoolKey: object.Key, SizeBytes: object.Size, Sha256: object.SHA256,
			Envelope: &events.Envelope{MailFrom: "sender@example.com", RcptTo: []*events.Recipient{{Address: "bob@remote.example"}}},
		},
		DeliveryTarget: &events.SmtpDeliveryTarget{Target: &events.SmtpDeliveryTarget_DirectMx{DirectMx: &events.DirectMxDelivery{}}},
		HeaderBlock:    []byte("Message-ID: <" + messageID.String() + "@example.com>\r\n"),
	}
	require.NoError(t, b.client.Publish(ctx, messaging.PoolSubject(poolID), task))
	return task
}

// outcomes returns every outcome in OUTCOMES.
func (b *edgeBus) outcomes(t *testing.T) []*events.DeliveryOutcome {
	t.Helper()
	stream, err := b.js.Stream(t.Context(), messaging.OutcomesStreamName)
	require.NoError(t, err)
	info, err := stream.Info(t.Context())
	require.NoError(t, err)
	var outcomes []*events.DeliveryOutcome
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		raw, err := stream.GetMsg(t.Context(), seq)
		if err != nil {
			continue
		}
		var outcome events.DeliveryOutcome
		require.NoError(t, proto.Unmarshal(raw.Data, &outcome))
		outcomes = append(outcomes, &outcome)
	}
	return outcomes
}

// pending returns how many of the pool's tasks are waiting or held by an agent.
func (b *edgeBus) pending(t *testing.T) (waiting uint64, held int) {
	t.Helper()
	consumer, err := b.js.Consumer(t.Context(), messaging.PoolStreamName(b.poolID), messaging.PoolConsumerName)
	require.NoError(t, err)
	info, err := consumer.Info(t.Context())
	require.NoError(t, err)
	return info.NumPending, info.NumAckPending
}

// blockingTransport holds every delivery until released, and reports each one it starts.
type blockingTransport struct {
	started chan string
	release chan struct{}
	result  smtp.DeliveryResult
}

func (b *blockingTransport) Deliver(_ context.Context, task *events.SmtpEgressTask, _ smtp.Message, _ smtp.DeliverySource) smtp.DeliveryResult {
	b.started <- task.GetMetadata().GetTaskId()
	if b.release != nil {
		<-b.release
	}
	return b.result
}

type noDNS struct{}

func (noDNS) LookupAddr(context.Context, string) ([]string, error) {
	return nil, errors.New("no dns in tests")
}
func (noDNS) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return nil, errors.New("no dns in tests")
}

type runningAgent struct {
	agent  *Agent
	conn   *nats.Conn
	cancel context.CancelFunc
	done   chan error
}

// startAgent runs an agent on its own connection, as a separate machine would.
func (b *edgeBus) startAgent(t *testing.T, agentID uuid.UUID, ip string, transport smtp.Transport) *runningAgent {
	t.Helper()
	b.configure(t, agentID, ip)
	return b.runAgent(t, agentID, transport, 4)
}

// runAgent runs an already configured agent with maxConcurrent slots, 4 in flight per IP.
func (b *edgeBus) runAgent(t *testing.T, agentID uuid.UUID, transport smtp.Transport, maxConcurrent int) *runningAgent {
	t.Helper()
	conn, err := nats.Connect(b.url)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	store, err := spool.Open(t.Context(), js)
	require.NoError(t, err)
	suppressionKV, err := js.KeyValue(t.Context(), messaging.SuppressionBucket)
	require.NoError(t, err)
	holds := NewHolds()
	publisher := jsPublisher{js: js}
	sender, err := smtp.NewSender(smtp.SenderConfig{
		AgentID: agentID.String(), OutcomeSubject: messaging.OutcomeSubject(agentID), ScratchDir: t.TempDir(),
	}, smtp.SenderDeps{
		Transport: transport, Retrier: smtp.NewRetrier(delivery.NewRetryPolicy(config.SMTPEgressRetry{})),
		Holds: holds, Suppression: NewSuppression(suppressionKV), Messages: store, Outcomes: publisher,
	})
	require.NoError(t, err)
	agent, err := NewAgent(AgentConfig{
		AgentID: agentID, MaxConcurrent: maxConcurrent, MaxInFlightPerIP: 4, FetchWait: time.Second, TaskTimeout: 3 * time.Second,
		ReportInterval: time.Minute, CountersInterval: time.Minute, Resolver: noDNS{},
	}, js, sender, publisher, holds, nil)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	running := &runningAgent{agent: agent, conn: conn, cancel: cancel, done: make(chan error, 1)}
	go func() { running.done <- agent.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-running.done
	})
	return running
}

// jsPublisher publishes through an agent's own connection.
type jsPublisher struct{ js jetstream.JetStream }

func (p jsPublisher) Publish(ctx context.Context, subject string, msg proto.Message, opts ...messaging.PublishOption) error {
	data, err := proto.Marshal(msg)
	if err != nil {
		return err
	}
	var publishOpts []jetstream.PublishOpt
	if outcome, ok := msg.(*events.DeliveryOutcome); ok {
		publishOpts = append(publishOpts, jetstream.WithMsgID(outcome.GetOutcomeId()))
	}
	_, err = p.js.Publish(ctx, subject, data, publishOpts...)
	return err
}

func receive(t *testing.T, started <-chan string) string {
	t.Helper()
	select {
	case id := <-started:
		return id
	case <-time.After(30 * time.Second):
		t.Fatal("no delivery started")
		return ""
	}
}

// The control plane republishes an agent's configuration after every report. An identical entry
// leaves the running pools alone; restarting them on each report interrupted every consumer.
func TestAgentKeepsItsPoolsForAnUnchangedConfiguration(t *testing.T) {
	b := newEdgeBus(t)
	agentID := uuid.New()
	running := b.startAgent(t, agentID, "192.0.2.1", &blockingTransport{})
	var first *Pool
	require.Eventually(t, func() bool {
		first = running.agent.Pools()[b.poolID]
		return first != nil
	}, 30*time.Second, 50*time.Millisecond, "the agent starts its pool")

	b.configure(t, agentID, "192.0.2.1")
	require.Never(t, func() bool { return running.agent.Pools()[b.poolID] != first },
		2*time.Second, 50*time.Millisecond, "an identical configuration does not restart the pool")

	b.configure(t, agentID, "192.0.2.9")
	require.Eventually(t, func() bool { return running.agent.Pools()[b.poolID] != first },
		30*time.Second, 50*time.Millisecond, "a changed configuration still does")
}

// Idle pools must not hold the machine's slots between them: with three pools whose IPs could
// each take 4 deliveries and only 4 slots on the machine, a task in the third pool is still
// delivered while the other two pools' streams stay empty.
func TestAgentIdlePoolsLeaveSlotsForABusyOne(t *testing.T) {
	b := newEdgeBus(t)
	quiet1, quiet2 := b.addPool(t), b.addPool(t)
	agentID := uuid.New()
	b.configurePools(t, agentID, map[string]uuid.UUID{"192.0.2.1": quiet1, "192.0.2.2": quiet2, "192.0.2.3": b.poolID})
	transport := &blockingTransport{started: make(chan string, 1), result: smtp.DeliveryResult{Status: smtp.DeliveryStatusDelivered}}
	running := b.runAgent(t, agentID, transport, 4)
	require.Eventually(t, func() bool { return len(running.agent.Pools()) == 3 },
		30*time.Second, 50*time.Millisecond, "the agent starts its three pools")

	task := b.publishTask(t, uuid.New())
	select {
	case id := <-transport.started:
		assert.Equal(t, task.GetMetadata().GetTaskId(), id)
	case <-time.After(20 * time.Second):
		t.Fatal("the busy pool's task was not delivered while two idle pools held the machine's slots")
	}
}

// An agent that dies holding a task leaves it to be redelivered to another agent, not lost.
func TestAgentKilledMidTaskLeavesItToAnother(t *testing.T) {
	b := newEdgeBus(t)
	first := &blockingTransport{started: make(chan string, 1), release: make(chan struct{})}
	dying := b.startAgent(t, uuid.New(), "192.0.2.1", first)
	task := b.publishTask(t, uuid.New())
	require.Equal(t, task.GetMetadata().GetTaskId(), receive(t, first.started))

	// The machine dies mid-transfer: its connection goes, and its delivery never reports.
	dying.conn.Close()
	close(first.release)

	second := &blockingTransport{started: make(chan string, 1), result: smtp.DeliveryResult{Status: smtp.DeliveryStatusDelivered, SMTPCode: 250}}
	b.startAgent(t, uuid.New(), "192.0.2.2", second)
	require.Equal(t, task.GetMetadata().GetTaskId(), receive(t, second.started), "the task is redelivered to the other agent")

	require.Eventually(t, func() bool {
		waiting, held := b.pending(t)
		return waiting == 0 && held == 0
	}, 30*time.Second, 100*time.Millisecond, "the second agent acknowledges it")
	outcomes := b.outcomes(t)
	require.Len(t, outcomes, 1, "the dead agent published nothing")
	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_DELIVERED, outcomes[0].GetResult())
	assert.Equal(t, uint32(2), outcomes[0].GetAttempt())
	assert.Equal(t, "192.0.2.2", outcomes[0].GetSourceIp())
}

// A held workspace's task is acknowledged as suppressed with the hold as its reason, and never
// delivered again.
func TestAgentAcknowledgesAHeldWorkspacesTask(t *testing.T) {
	b := newEdgeBus(t)
	tenantID := uuid.New()
	holdsKV, err := b.js.KeyValue(t.Context(), messaging.EdgeHoldsBucket)
	require.NoError(t, err)
	held, err := proto.Marshal(&events.TenantHolds{Outbound: true})
	require.NoError(t, err)
	_, err = holdsKV.Put(t.Context(), messaging.HoldKey(tenantID), held)
	require.NoError(t, err)

	transport := &blockingTransport{started: make(chan string, 4), result: smtp.DeliveryResult{Status: smtp.DeliveryStatusDelivered}}
	b.startAgent(t, uuid.New(), "192.0.2.1", transport)
	task := b.publishTask(t, tenantID)

	require.Eventually(t, func() bool { return len(b.outcomes(t)) == 1 }, 30*time.Second, 100*time.Millisecond)
	time.Sleep(2 * ackWait)

	outcomes := b.outcomes(t)
	require.Len(t, outcomes, 1, "acknowledged, so never redelivered")
	assert.Equal(t, task.GetMetadata().GetTaskId(), outcomes[0].GetMetadata().GetTaskId())
	assert.Equal(t, events.DeliveryResult_DELIVERY_RESULT_SUPPRESSED, outcomes[0].GetResult())
	assert.Equal(t, events.SuppressionCause_SUPPRESSION_CAUSE_OUTBOUND_HOLD, outcomes[0].GetSuppressionCause())
	waiting, heldCount := b.pending(t)
	assert.Zero(t, waiting)
	assert.Zero(t, heldCount)
	assert.Empty(t, transport.started, "nothing was sent")
}

// traceTransport reports the trace each delivery runs in.
type traceTransport struct{ traces chan trace.TraceID }

func (tt traceTransport) Deliver(ctx context.Context, _ *events.SmtpEgressTask, _ smtp.Message, _ smtp.DeliverySource) smtp.DeliveryResult {
	tt.traces <- trace.SpanContextFromContext(ctx).TraceID()
	return smtp.DeliveryResult{Status: smtp.DeliveryStatusDelivered}
}

func TestAgentDeliversInTheTraceThatQueuedTheTask(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previousProvider, previousPropagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		otel.SetTextMapPropagator(previousPropagator)
	})

	b := newEdgeBus(t)
	transport := traceTransport{traces: make(chan trace.TraceID, 1)}
	b.startAgent(t, uuid.New(), "192.0.2.1", transport)
	ctx, accept := provider.Tracer("test").Start(t.Context(), "accept")
	b.publishTaskIn(t, ctx, b.poolID, uuid.New())
	accept.End()

	select {
	case traceID := <-transport.traces:
		assert.Equal(t, accept.SpanContext().TraceID(), traceID)
	case <-time.After(30 * time.Second):
		t.Fatal("no delivery started")
	}
	require.Eventually(t, func() bool {
		for _, span := range recorder.Ended() {
			if span.Name() == "corbie.edge.deliver" {
				return span.Parent().TraceID() == accept.SpanContext().TraceID() && span.SpanKind() == trace.SpanKindConsumer
			}
		}
		return false
	}, 30*time.Second, 100*time.Millisecond)
}
