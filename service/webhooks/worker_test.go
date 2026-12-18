// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooks

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

// nakMsg records the redelivery a worker schedules; any other method panics.
type nakMsg struct {
	jetstream.Msg
	delay time.Duration
}

func (m *nakMsg) NakWithDelay(delay time.Duration) error {
	m.delay = delay
	return nil
}

func TestRetryLogsTheFailureWithItsContext(t *testing.T) {
	var logs bytes.Buffer
	sub := &db.ListWebhookSubscriptionTargetsRow{TenantID: uuid.New(), WebhookID: uuid.New()}
	w := &worker{
		svc:            &Service{logger: slog.New(slog.NewJSONHandler(&logs, nil))},
		subscriptionID: uuid.New(),
		listenerID:     uuid.New(),
	}
	w.sub.Store(sub)
	msg := &nakMsg{}

	w.retry(context.Background(), msg, 30*time.Second, "task-1",
		result{reason: "transport error", cause: `Post "https://hooks.example": connection refused`})

	assert.Equal(t, 30*time.Second, msg.delay, "the redelivery is scheduled as before")
	var record map[string]any
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &record))
	assert.Equal(t, "webhook delivery failed; will retry", record["msg"])
	assert.Equal(t, "INFO", record["level"])
	assert.Equal(t, sub.TenantID.String(), record["tenant_id"])
	assert.Equal(t, sub.WebhookID.String(), record["webhook_id"])
	assert.Equal(t, w.subscriptionID.String(), record["subscription_id"])
	assert.Equal(t, w.listenerID.String(), record["listener_id"])
	assert.Equal(t, "task-1", record["event_id"])
	assert.Equal(t, "transport error", record["reason"])
	assert.Equal(t, `Post "https://hooks.example": connection refused`, record["err"])
	assert.Equal(t, true, record["will_retry"])
}
