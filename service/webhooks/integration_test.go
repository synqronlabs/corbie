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
	rows []db.ListNotificationWebhooksRow
}

func (s *staticStore) ListNotificationWebhooks(context.Context) ([]db.ListNotificationWebhooksRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.ListNotificationWebhooksRow(nil), s.rows...), nil
}

type staticSecrets struct{}

func (staticSecrets) GetWebhookEndpoint(context.Context, uuid.UUID, string) (secrets.WebhookEndpointSecret, error) {
	return secrets.WebhookEndpointSecret{SigningKID: "k1", SigningSecret: "s3cret"}, nil
}

func (staticSecrets) GetWebhookEndpointCredential(context.Context, uuid.UUID, string) (string, error) {
	return "", nil
}

// TestDeliversEachEventUntilAcknowledged publishes two events to a listener whose webhook fails
// the first attempt, and expects both delivered, the failed one again with the same ID.
func TestDeliversEachEventUntilAcknowledged(t *testing.T) {
	client := testutil.NewNATSClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tenantID, listenerID := uuid.New(), uuid.New()

	consumers, err := bus.NewNotificationConsumers(client.JetStream())
	require.NoError(t, err)
	require.NoError(t, consumers.EnsureWebhookConsumer(ctx, tenantID, listenerID))
	require.NoError(t, consumers.EnsureListenerConsumer(ctx, tenantID, listenerID))

	var calls atomic.Int32
	delivered := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		delivered <- r.Header.Get(httpcall.RequestIDHeader) + " " + r.Header.Get(EventHeader)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	store := &staticStore{rows: []db.ListNotificationWebhooksRow{{
		TenantID: tenantID, ListenerID: listenerID, WebhookID: uuid.New(), TargetUrl: server.URL, VaultPath: "v", SigningKid: "k1",
	}}}
	svc, err := New(Options{
		Logger: slog.New(slog.DiscardHandler), Store: store, Secrets: staticSecrets{}, Consumers: client.JetStream(),
		HTTPClient: server.Client(),
	})
	require.NoError(t, err)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = svc.Run(ctx)
	}()

	publisher, err := notify.NewPublisher(client, func(context.Context, string, string) (bool, error) { return true, nil })
	require.NoError(t, err)
	require.NoError(t, publisher.Publish(ctx, tenantID.String(), listenerID.String(), notify.KindAccepted, "event-1", []byte(`{"n":1}`)))
	require.NoError(t, publisher.Publish(ctx, tenantID.String(), listenerID.String(), notify.KindAccepted, "event-2", []byte(`{"n":2}`)))

	got := map[string]bool{}
	for len(got) < 2 {
		select {
		case id := <-delivered:
			got[id] = true
		case <-time.After(30 * time.Second):
			t.Fatalf("delivered %v of 2 events", got)
		}
	}
	assert.True(t, got["event-1 accepted"])
	assert.True(t, got["event-2 accepted"])
	assert.Equal(t, int32(3), calls.Load(), "one failed attempt and two deliveries")

	// The SDK's own consumer still holds both events: the webhook does not take them from it.
	info, err := client.JetStream().Consumer(ctx, bus.ClientNotifyStreamName, bus.ClientNotifyDurableName(listenerID.String()))
	require.NoError(t, err)
	assert.Equal(t, uint64(2), info.CachedInfo().NumPending)

	cancel()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the service did not stop")
	}
}
