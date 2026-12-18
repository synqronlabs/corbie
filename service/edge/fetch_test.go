// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fetchJS hands out a pool consumer that is never fetched from.
type fetchJS struct{ jetstream.JetStream }

type idleConsumer struct{ jetstream.Consumer }

func (fetchJS) Consumer(context.Context, string, string) (jetstream.Consumer, error) {
	return idleConsumer{}, nil
}

func newFetchAgent(t *testing.T, logs *bytes.Buffer) *Agent {
	t.Helper()
	agent := newLoggingReportAgent(t, nil, reportResolver{}, slog.New(slog.NewTextHandler(logs, nil)))
	agent.js = fetchJS{}
	return agent
}

// A pool with no IP on this agent never gains one until the configuration changes, which restarts
// the loops, so its loop says so once and stops instead of waiting silently forever.
func TestFetchLoopStopsForAPoolWithoutIPs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		agent := newFetchAgent(t, &logs)
		poolID := uuid.New()

		var deliveries sync.WaitGroup
		agent.fetchLoop(t.Context(), poolID, NewPool(time.Now(), nil), &deliveries)

		assert.Equal(t, 1, strings.Count(logs.String(), "edge pool has no IP on this agent"))
		assert.Contains(t, logs.String(), "pool_id="+poolID.String())
		assert.Equal(t, 1, agent.slots.idle(), "no slot is held")
	})
}

func TestReserveReportsAPoolWithoutIPs(t *testing.T) {
	var logs bytes.Buffer
	agent := newFetchAgent(t, &logs)

	reservations, err := agent.reserve(context.Background(), uuid.New(), NewPool(time.Now(), nil), 1)

	require.ErrorIs(t, err, errNoIPs)
	assert.Empty(t, reservations)
	assert.Equal(t, 1, agent.slots.idle(), "no slot is held")
}

func TestReserveTakesAnIPAndASlot(t *testing.T) {
	var logs bytes.Buffer
	agent := newFetchAgent(t, &logs)
	ip := netip.MustParseAddr("203.0.113.7")
	pool := NewPool(time.Now(), []PoolIP{{Public: ip, Bind: ip, MaxInFlight: 1}})

	reservations, err := agent.reserve(context.Background(), uuid.New(), pool, 1)

	require.NoError(t, err)
	require.Len(t, reservations, 1)
	assert.Equal(t, ip, reservations[0].Public)
	assert.Zero(t, agent.slots.idle())
}

// A failure that lasts is logged when it starts and when it ends, not at every retry.
func TestReserveFailuresLogOnlyChanges(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	var failures reserveFailures
	failed := errors.New("boom")

	for range 3 {
		assert.True(t, failures.observe(context.Background(), logger, failed))
	}
	assert.False(t, failures.observe(context.Background(), logger, nil))
	assert.False(t, failures.observe(context.Background(), logger, nil))

	assert.Equal(t, 1, strings.Count(logs.String(), "edge pool reservation failed"))
	assert.Equal(t, 1, strings.Count(logs.String(), "edge pool reservation recovered"))
}
