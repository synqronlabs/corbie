// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	ipA = netip.MustParseAddr("192.0.2.1")
	ipB = netip.MustParseAddr("192.0.2.2")
)

func TestScheduleDailyCapFollowsTheSteps(t *testing.T) {
	start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	schedule := Schedule{StartedAt: start, Steps: []Step{{Day: 1, DailyCap: 50}, {Day: 3, DailyCap: 200}, {Day: 10, DailyCap: 1000}}}

	for _, test := range []struct {
		at   time.Time
		want uint64
	}{
		{at: start.Add(-time.Hour), want: 50},
		{at: start, want: 50},
		{at: start.Add(47 * time.Hour), want: 50},
		{at: start.Add(48 * time.Hour), want: 200},
		{at: start.Add(9 * day), want: 1000},
		{at: start.Add(400 * day), want: 1000},
	} {
		got, capped := schedule.DailyCap(test.at)
		assert.True(t, capped)
		assert.Equal(t, test.want, got, test.at)
	}
	_, capped := Schedule{}.DailyCap(start)
	assert.False(t, capped, "an IP without a schedule is warm")
}

func TestPoolSpendsTheCapAsARate(t *testing.T) {
	now := time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC)
	// 2,880 a day is two a minute, so the five-minute burst holds ten.
	pool := NewPool(now, []PoolIP{{Public: ipA, Bind: ipA, MaxInFlight: 100,
		Schedule: Schedule{StartedAt: now, Steps: []Step{{Day: 1, DailyCap: 2880}}}}})

	ready, _, err := pool.Ready(now)
	require.NoError(t, err)
	assert.Equal(t, 10, ready)
	for range 10 {
		reservation, _, err := pool.Reserve(now)
		require.NoError(t, err)
		require.NotNil(t, reservation)
	}
	reservation, wait, err := pool.Reserve(now)
	require.NoError(t, err)
	assert.Nil(t, reservation)
	assert.Equal(t, 30*time.Second, wait, "one token a half-minute")

	ready, _, err = pool.Ready(now.Add(time.Minute))
	require.NoError(t, err)
	assert.Equal(t, 2, ready)
}

func TestPoolStopsAtTheDailyCapUntilTomorrow(t *testing.T) {
	now := time.Date(2027, 1, 5, 18, 0, 0, 0, time.UTC)
	pool := NewPool(now, []PoolIP{{Public: ipA, Bind: ipA, MaxInFlight: 10, SentToday: 50,
		Schedule: Schedule{StartedAt: now, Steps: []Step{{Day: 1, DailyCap: 50}}}}})

	ready, wait, err := pool.Ready(now)
	require.NoError(t, err)
	assert.Zero(t, ready)
	assert.Equal(t, 6*time.Hour, wait)

	ready, _, err = pool.Ready(now.Add(6 * time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 1, ready, "a new day starts a new count")
}

func TestPoolBoundsDeliveriesInFlight(t *testing.T) {
	now := time.Now()
	pool := NewPool(now, []PoolIP{{Public: ipA, Bind: ipA, MaxInFlight: 1}, {Public: ipB, Bind: ipB, MaxInFlight: 1}})

	first, _, err := pool.Reserve(now)
	require.NoError(t, err)
	second, _, err := pool.Reserve(now)
	require.NoError(t, err)
	assert.ElementsMatch(t, []netip.Addr{ipA, ipB}, []netip.Addr{first.Public, second.Public})

	none, wait, err := pool.Reserve(now)
	require.NoError(t, err)
	assert.Nil(t, none)
	assert.Zero(t, wait, "a busy pool waits for a delivery to finish")

	first.Release(now, false)
	select {
	case <-pool.changed:
	default:
		t.Fatal("a release wakes the fetch loop")
	}
	ready, _, err := pool.Ready(now)
	require.NoError(t, err)
	assert.Equal(t, 1, ready)
}

func TestReleaseRefundsAnAttemptNoServerAnswered(t *testing.T) {
	now := time.Date(2027, 1, 5, 18, 0, 0, 0, time.UTC)
	pool := NewPool(now, []PoolIP{{Public: ipA, Bind: ipA, MaxInFlight: 10, SentToday: 49,
		Schedule: Schedule{StartedAt: now, Steps: []Step{{Day: 1, DailyCap: 50}}}}})

	reservation, _, err := pool.Reserve(now)
	require.NoError(t, err)
	require.NotNil(t, reservation)
	reservation.Use()
	assert.Equal(t, uint64(50), pool.SentToday(now)[ipA])

	reservation.Release(now, true)
	assert.Equal(t, uint64(49), pool.SentToday(now)[ipA])
	ready, _, err := pool.Ready(now)
	require.NoError(t, err)
	assert.Equal(t, 1, ready)
}

func TestPoolWithoutIPs(t *testing.T) {
	_, _, err := NewPool(time.Now(), nil).Ready(time.Now())
	require.ErrorIs(t, err, errNoIPs)
}

// A reservation waiting for a task is not a send. The fetch loop holds one per free slot while it
// waits for tasks, and counting them reported sends that never happened: the control plane
// republished the inflated count, a restarted pool seeded itself from it, and the count grew on
// every report.
func TestPoolCountsOnlyReservationsThatCarryATask(t *testing.T) {
	now := time.Date(2027, 1, 5, 18, 0, 0, 0, time.UTC)
	pool := NewPool(now, []PoolIP{{Public: ipA, Bind: ipA, MaxInFlight: 10, SentToday: 7}})

	idle, _, err := pool.Reserve(now)
	require.NoError(t, err)
	used, _, err := pool.Reserve(now)
	require.NoError(t, err)
	used.Use()

	assert.Equal(t, uint64(8), pool.SentToday(now)[ipA])
	assert.Equal(t, uint64(8), pool.IPs(now)[0].SentToday)

	idle.Release(now, true)
	used.Release(now, false)
	assert.Equal(t, uint64(8), pool.SentToday(now)[ipA])
}
