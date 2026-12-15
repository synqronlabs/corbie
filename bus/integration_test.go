// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package bus_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	natsmod "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	"corbie.sh/testutil"
)

func TestPublishSubscribeRoundtrip(t *testing.T) {
	client := testutil.NewNATSClient(t)
	ctx := context.Background()

	const (
		streamName   = "TEST"
		subject      = "test.events"
		consumerName = "test-consumer"
	)

	// Create a stream for the test.
	js := client.JetStream()
	_, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name:     streamName,
		Subjects: []string{"test.>"},
	})
	require.NoError(t, err)

	// Publish a protobuf message.
	sent := &events.Envelope{
		MailFrom: "sender@example.com",
		RcptTo: []*events.Recipient{
			{Address: "rcpt@example.com"},
		},
		BodyType: events.BodyType_BODY_TYPE_8BITMIME,
	}
	err = client.Publish(ctx, subject, sent)
	require.NoError(t, err)

	// Subscribe and verify roundtrip fidelity.
	received := make(chan *events.Envelope, 1)
	cc, err := bus.Subscribe(
		ctx, client, bus.Durable{Stream: streamName, Consumer: consumerName, Subject: subject},
		func() *events.Envelope { return &events.Envelope{} },
		func(_ context.Context, msg *events.Envelope) error {
			received <- msg
			return nil
		},
	)
	require.NoError(t, err)
	defer cc.Stop()

	select {
	case got := <-received:
		assert.Equal(t, sent.MailFrom, got.MailFrom)
		require.Len(t, got.RcptTo, 1)
		assert.Equal(t, "rcpt@example.com", got.RcptTo[0].Address)
		assert.Equal(t, events.BodyType_BODY_TYPE_8BITMIME, got.BodyType)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for message")
	}
}

func TestSupervisedConsumerRecreatesDeletedDurable(t *testing.T) {
	client := testutil.NewNATSClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const (
		streamName   = "SUPERVISED"
		subject      = "supervised.events"
		consumerName = "supervised-consumer"
	)

	js := client.JetStream()
	_, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: streamName, Subjects: []string{"supervised.>"}})
	require.NoError(t, err)
	legacyConsumer, err := js.CreateOrUpdateConsumer(ctx, streamName, jetstream.ConsumerConfig{
		Name:          consumerName,
		FilterSubject: subject,
		AckPolicy:     jetstream.AckExplicitPolicy,
	})
	require.NoError(t, err)
	legacyInfo, err := legacyConsumer.Info(ctx)
	require.NoError(t, err)
	assert.Empty(t, legacyInfo.Config.Durable)
	_, err = js.Publish(ctx, subject, []byte("already handled"))
	require.NoError(t, err)
	_, err = js.Publish(ctx, subject, []byte("pending during migration"))
	require.NoError(t, err)
	legacyBatch, err := legacyConsumer.Fetch(1, jetstream.FetchMaxWait(5*time.Second))
	require.NoError(t, err)
	legacyMessage := <-legacyBatch.Messages()
	require.Equal(t, "already handled", string(legacyMessage.Data()))
	require.NoError(t, legacyMessage.Ack())
	require.Eventually(t, func() bool {
		currentInfo, infoErr := legacyConsumer.Info(ctx)
		return infoErr == nil && currentInfo.AckFloor.Stream == 1
	}, 5*time.Second, 100*time.Millisecond)

	received := make(chan string, 2)
	consumer, err := client.StartConsumer(ctx, streamName, jetstream.ConsumerConfig{
		Name:          consumerName,
		FilterSubject: subject,
		AckPolicy:     jetstream.AckExplicitPolicy,
	}, 1, slog.Default(), func(messageCtx context.Context, msg jetstream.Msg) {
		if ackErr := msg.DoubleAck(messageCtx); ackErr != nil {
			t.Errorf("ack supervised message: %v", ackErr)
			return
		}
		received <- string(msg.Data())
	})
	require.NoError(t, err)
	defer consumer.Stop()

	infoConsumer, err := js.Consumer(ctx, streamName, consumerName)
	require.NoError(t, err)
	info, err := infoConsumer.Info(ctx)
	require.NoError(t, err)
	assert.Equal(t, consumerName, info.Config.Name)
	assert.Equal(t, consumerName, info.Config.Durable)
	assert.Zero(t, info.Config.InactiveThreshold)

	awaitDelivery(t, received, "pending during migration", false)

	require.NoError(t, js.DeleteConsumer(ctx, streamName, consumerName))

	require.Eventually(t, func() bool {
		recreated, consumerErr := js.Consumer(ctx, streamName, consumerName)
		if consumerErr != nil {
			return false
		}
		recreatedInfo, infoErr := recreated.Info(ctx)
		return infoErr == nil && recreatedInfo.Config.Durable == consumerName && client.ConsumerHealth() == nil
	}, 45*time.Second, 250*time.Millisecond)

	_, err = js.Publish(ctx, subject, []byte("after deletion"))
	require.NoError(t, err)
	awaitDelivery(t, received, "after deletion", true)
}

func TestStartConsumerProcessesMessagesConcurrently(t *testing.T) {
	client := testutil.NewNATSClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const (
		streamName   = "CONCURRENT"
		subject      = "concurrent.events"
		consumerName = "concurrent-consumer"
		concurrency  = 3
	)
	js := client.JetStream()
	_, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: streamName, Subjects: []string{"concurrent.>"}})
	require.NoError(t, err)

	for range concurrency {
		_, err = js.Publish(ctx, subject, []byte("payload"))
		require.NoError(t, err)
	}

	started := make(chan struct{}, concurrency)
	release := make(chan struct{})
	consumer, err := client.StartConsumer(ctx, streamName, jetstream.ConsumerConfig{
		Name:          consumerName,
		Durable:       consumerName,
		FilterSubject: subject,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       30 * time.Second,
		MaxAckPending: concurrency,
	}, concurrency, slog.Default(), func(messageCtx context.Context, msg jetstream.Msg) {
		started <- struct{}{}
		select {
		case <-release:
		case <-messageCtx.Done():
			return
		}
		_ = msg.Ack()
	})
	require.NoError(t, err)
	defer consumer.Stop()

	for i := range concurrency {
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatalf("only %d of %d handlers started concurrently", i, concurrency)
		}
	}
	close(release)
}

func awaitDelivery(t *testing.T, received <-chan string, expected string, allowRedelivery bool) {
	t.Helper()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	for {
		select {
		case actual := <-received:
			if actual == expected {
				return
			}
			if !allowRedelivery {
				t.Fatalf("received unexpected message %q while waiting for %q", actual, expected)
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for message %q", expected)
		}
	}
}

func TestBootstrapStreamsRejectsServerBelowWirePayloadLimit(t *testing.T) {
	ctx := context.Background()
	ctr, err := natsmod.Run(ctx, "nats:2.14.5-alpine",
		testcontainers.WithWaitStrategy(
			wait.ForLog("Server is ready").WithStartupTimeout(30*time.Second),
		),
	)
	require.NoError(t, err)
	t.Cleanup(func() {
		if err := ctr.Terminate(ctx); err != nil {
			t.Errorf("terminate nats container: %v", err)
		}
	})

	url, err := ctr.ConnectionString(ctx)
	require.NoError(t, err)

	client, err := bus.New(url, 10*time.Second)
	require.NoError(t, err)
	t.Cleanup(client.Close)

	err = client.BootstrapStreams(ctx)
	require.Error(t, err)
	assert.ErrorContains(t, err, "max_payload")
}

// ListenerConsumers reads back what the server stored: a consumer EnsureListenerConsumer made is
// current, one with other settings is not, and consumers with other names are left out.
func TestListenerConsumersReportsWhichConsumersAreCurrent(t *testing.T) {
	client := testutil.NewNATSClient(t)
	ctx := context.Background()
	js := client.JetStream()
	_, err := js.Stream(ctx, bus.ClientNotifyStreamName)
	require.NoError(t, err, "the test server bootstraps CLIENT_NOTIFY")
	consumers, err := bus.NewNotificationConsumers(js)
	require.NoError(t, err)

	tenantID, current, outdated := uuid.New(), uuid.New(), uuid.New()
	require.NoError(t, consumers.EnsureListenerConsumer(ctx, tenantID, current))
	outdatedName := bus.ClientNotifyDurableName(outdated.String())
	_, err = js.CreateOrUpdateConsumer(ctx, bus.ClientNotifyStreamName, jetstream.ConsumerConfig{
		Durable: outdatedName, Name: outdatedName, AckPolicy: jetstream.AckExplicitPolicy,
		FilterSubject: bus.ClientNotifyListenerWildcard(tenantID.String(), outdated.String()),
	})
	require.NoError(t, err)
	_, err = js.CreateOrUpdateConsumer(ctx, bus.ClientNotifyStreamName, jetstream.ConsumerConfig{
		Durable: "hook-other", AckPolicy: jetstream.AckExplicitPolicy,
	})
	require.NoError(t, err)

	found, err := consumers.ListenerConsumers(ctx)
	require.NoError(t, err)
	assert.Equal(t, map[uuid.UUID]bool{current: true, outdated: false}, found)

	require.NoError(t, consumers.EnsureListenerConsumer(ctx, tenantID, outdated))
	found, err = consumers.ListenerConsumers(ctx)
	require.NoError(t, err)
	assert.True(t, found[outdated], "ensuring brings an outdated consumer up to date")
}
