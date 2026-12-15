// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package webhooks

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/bus"
	"corbie.sh/notify"
	"corbie.sh/routing/httpcall"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

type staticStore struct {
	mu   sync.Mutex
	rows []db.ListWebhookSubscriptionTargetsRow
}

func (s *staticStore) ListWebhookSubscriptionTargets(context.Context) ([]db.ListWebhookSubscriptionTargetsRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.ListWebhookSubscriptionTargetsRow(nil), s.rows...), nil
}

type staticSecrets struct{}

func (staticSecrets) GetWebhookEndpoint(context.Context, uuid.UUID, string) (secrets.WebhookEndpointSecret, error) {
	return secrets.WebhookEndpointSecret{SigningKID: "k1", SigningSecret: "s3cret"}, nil
}

func (staticSecrets) GetWebhookEndpointCredential(context.Context, uuid.UUID, string) (string, error) {
	return "", nil
}

// recorder is a webhook endpoint that records each delivery as "<event id> <event type>", failing
// its first failFirst requests with a 503.
type recorder struct {
	calls     atomic.Int32
	failFirst int32
	delivered chan string
	server    *httptest.Server
}

func newRecorder(t *testing.T, failFirst int32) *recorder {
	t.Helper()
	r := &recorder{failFirst: failFirst, delivered: make(chan string, 8)}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
		if r.calls.Add(1) <= r.failFirst {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		r.delivered <- req.Header.Get(httpcall.RequestIDHeader) + " " + req.Header.Get(EventHeader)
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(r.server.Close)
	return r
}

// await collects n deliveries, failing the test if they do not arrive.
func (r *recorder) await(t *testing.T, n int) map[string]bool {
	t.Helper()
	got := map[string]bool{}
	for len(got) < n {
		select {
		case id := <-r.delivered:
			got[id] = true
		case <-time.After(30 * time.Second):
			t.Fatalf("delivered %v of %d events", got, n)
		}
	}
	return got
}

// TestDeliversEachSubscriptionsEventsUntilAcknowledged runs two subscriptions on one listener: one
// selects every type and its endpoint fails the first attempt, the other selects only faults. An
// event published before the consumers exist, but after the subscriptions were created, is still
// delivered. Each subscription receives its own copy of what it selected, the unselected events
// are acknowledged without being sent, and the SDK's consumer still holds every event.
func TestDeliversEachSubscriptionsEventsUntilAcknowledged(t *testing.T) {
	client := testutil.NewNATSClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tenantID, listenerID := uuid.New(), uuid.New()
	created := time.Now().Add(-time.Second)
	every, faults := uuid.New(), uuid.New()

	publisher, err := notify.NewPublisher(client, func(context.Context, string, string) (bool, error) { return true, nil })
	require.NoError(t, err)
	publish := func(kind, id string) {
		require.NoError(t, publisher.Publish(ctx, tenantID.String(), listenerID.String(), kind, id, []byte(`{"id":"`+id+`"}`)))
	}
	publish(notify.KindAccepted, "event-1")

	consumers, err := bus.NewNotificationConsumers(client.JetStream())
	require.NoError(t, err)
	for _, id := range []uuid.UUID{every, faults} {
		require.NoError(t, consumers.EnsureSubscriptionConsumer(ctx, bus.SubscriptionConsumer{
			ID: id, TenantID: tenantID, ListenerID: listenerID, CreatedAt: created,
		}))
	}
	require.NoError(t, consumers.EnsureListenerConsumer(ctx, tenantID, listenerID))

	all, faultOnly := newRecorder(t, 1), newRecorder(t, 0)
	row := func(id uuid.UUID, url string, eventTypes ...string) db.ListWebhookSubscriptionTargetsRow {
		return db.ListWebhookSubscriptionTargetsRow{
			SubscriptionID: id, TenantID: tenantID, ListenerID: listenerID, EventTypes: eventTypes,
			WebhookID: uuid.New(), TargetUrl: url, VaultPath: "v", SigningKid: "k1",
		}
	}
	store := &staticStore{rows: []db.ListWebhookSubscriptionTargetsRow{
		row(every, all.server.URL, notify.AllKinds), row(faults, faultOnly.server.URL, notify.KindFault),
	}}
	svc, err := New(Options{
		Logger: slog.New(slog.DiscardHandler), Store: store, Secrets: staticSecrets{}, Consumers: client.JetStream(),
		HTTPClient: &http.Client{},
	})
	require.NoError(t, err)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = svc.Run(ctx)
	}()

	publish(notify.KindAccepted, "event-2")
	publish(notify.KindFault, "event-3")

	assert.Equal(t, map[string]bool{"event-1 accepted": true, "event-2 accepted": true, "event-3 fault": true}, all.await(t, 3))
	assert.Equal(t, int32(4), all.calls.Load(), "one failed attempt and three deliveries")
	assert.Equal(t, map[string]bool{"event-3 fault": true}, faultOnly.await(t, 1))
	require.Eventually(t, func() bool {
		info, err := client.JetStream().Consumer(ctx, bus.ClientNotifyStreamName, bus.SubscriptionDurableName(faults.String()))
		return err == nil && info.CachedInfo().NumPending == 0 && info.CachedInfo().NumAckPending == 0
	}, 10*time.Second, 200*time.Millisecond, "the unselected events are acknowledged")
	assert.Equal(t, int32(1), faultOnly.calls.Load(), "the unselected events are not sent")

	// The SDK's own consumer still holds every event: the subscriptions do not take them from it.
	info, err := client.JetStream().Consumer(ctx, bus.ClientNotifyStreamName, bus.ClientNotifyDurableName(listenerID.String()))
	require.NoError(t, err)
	assert.Equal(t, uint64(3), info.CachedInfo().NumPending)

	cancel()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the service did not stop")
	}
}
