// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

const testRamp = `[{"day":1,"daily_cap":50},{"day":3,"daily_cap":250},{"day":8,"daily_cap":1000}]`

type warmupFixture struct {
	ctx     context.Context
	pool    *pgxpool.Pool
	q       *db.Queries
	agentID uuid.UUID
	octet   int
}

func newWarmupFixture(t *testing.T) *warmupFixture {
	t.Helper()
	f := &warmupFixture{ctx: context.Background(), pool: testutil.NewPostgresPool(t)}
	f.q = db.New(f.pool)
	require.NoError(t, f.pool.QueryRow(f.ctx,
		`INSERT INTO edge_agents (name, status, credential_ref) VALUES ('edge-1', 'active', 'U1') RETURNING id`).Scan(&f.agentID))
	return f
}

// newPool adds an active marketing pool of weight 100 with the steps, or none for nil.
func (f *warmupFixture) newPool(t *testing.T, name string, steps *string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, f.pool.QueryRow(f.ctx,
		`INSERT INTO ip_pools (name, stream_type, status, weight, warmup_steps) VALUES ($1, 'marketing', 'active', 100, $2::jsonb) RETURNING id`,
		name, steps).Scan(&id))
	return id
}

// addIP adds an IP to the pool whose warmup started that many days and an hour ago, or not at all.
func (f *warmupFixture) addIP(t *testing.T, poolID uuid.UUID, status string, startedDaysAgo *int) uuid.UUID {
	t.Helper()
	f.octet++
	var started pgtype.Timestamptz
	if startedDaysAgo != nil {
		started = pgtype.Timestamptz{Time: time.Now().Add(-time.Duration(*startedDaysAgo)*24*time.Hour - time.Hour), Valid: true}
	}
	var pause *string
	if status == "paused" {
		pause = new("test")
	}
	var id uuid.UUID
	require.NoError(t, f.pool.QueryRow(f.ctx, `INSERT INTO ip_addresses
		(ip_address, agent_id, ptr_hostname, fcrdns_checked_at, pool_id, status, pause_reason, warmup_started_at)
		VALUES ($1::inet, $2, 'mta.example.test', now(), $3, $4, $5, $6) RETURNING id`,
		fmt.Sprintf("203.0.113.%d", f.octet), f.agentID, poolID, status, pause, started).Scan(&id))
	return id
}

func days(n int) *int { return &n }

// A pool's effective weight is its weight times the average warmth of its active IPs, an IP's
// warmth being its cap today over its pool's final cap, never below 5% of the weight.
func TestIntegrationPoolEffectiveWeightFollowsWarmth(t *testing.T) {
	f := newWarmupFixture(t)
	ramp := testRamp

	warm := f.newPool(t, "warm", nil)
	f.addIP(t, warm, "active", days(0))

	ramping := f.newPool(t, "ramping", &ramp)
	f.addIP(t, ramping, "active", days(3))  // day 4: 250 of 1000
	f.addIP(t, ramping, "active", days(10)) // day 11: 1000 of 1000
	f.addIP(t, ramping, "paused", days(0))  // paused: not counted

	fresh := f.newPool(t, "fresh", &ramp)
	f.addIP(t, fresh, "active", days(0)) // day 1: 50 of 1000, under the floor

	rows, err := f.q.ListIPPoolsByStreamType(f.ctx, "marketing")
	require.NoError(t, err)
	weights := make(map[uuid.UUID]float64, len(rows))
	for _, row := range rows {
		weights[row.IpPool.ID] = row.EffectiveWeight
		assert.EqualValues(t, 100, row.IpPool.Weight, "the stored weight is unchanged")
	}
	assert.InDelta(t, 100, weights[warm], 1e-9, "a pool without steps is warm")
	assert.InDelta(t, 62.5, weights[ramping], 1e-9, "the average of 25% and 100%")
	assert.InDelta(t, 5, weights[fresh], 1e-9, "5% (50 of 1000) is the floor")

	var tenantID uuid.UUID
	require.NoError(t, f.pool.QueryRow(f.ctx, `INSERT INTO tenants (slug) VALUES ('lessee') RETURNING id`).Scan(&tenantID))
	_, err = f.pool.Exec(f.ctx, `INSERT INTO dedicated_ip_leases (tenant_id, pool_id, ref) VALUES ($1, $2, 'main')`, tenantID, ramping)
	require.NoError(t, err)
	leased, err := f.q.ListLeasedIPPoolsForStreamType(f.ctx, db.ListLeasedIPPoolsForStreamTypeParams{TenantID: tenantID, StreamType: "marketing"})
	require.NoError(t, err)
	require.Len(t, leased, 1)
	assert.InDelta(t, 62.5, leased[0].EffectiveWeight, 1e-9)
	assert.True(t, leased[0].Eligible)
}

// An IP in a pool with steps that neither started nor sent in the idle period restarts its warmup.
func TestIntegrationRestartIdleIPAddressWarmup(t *testing.T) {
	f := newWarmupFixture(t)
	ramp := testRamp
	ramping := f.newPool(t, "ramping", &ramp)
	warm := f.newPool(t, "warm", nil)

	idle := f.addIP(t, ramping, "active", days(40))
	sentRecently := f.addIP(t, ramping, "active", days(40))
	startedRecently := f.addIP(t, ramping, "active", days(10))
	pausedIdle := f.addIP(t, ramping, "paused", days(40))
	noSteps := f.addIP(t, warm, "active", days(40))
	_, err := f.pool.Exec(f.ctx, `UPDATE ip_addresses SET last_sent_at = now() - interval '45 days' WHERE id = $1`, idle)
	require.NoError(t, err)
	_, err = f.pool.Exec(f.ctx, `UPDATE ip_addresses SET last_sent_at = now() - interval '2 days' WHERE id = $1`, sentRecently)
	require.NoError(t, err)

	restarted, err := f.q.RestartIdleIPAddressWarmup(f.ctx, pgtype.Timestamptz{Time: time.Now().Add(-30 * 24 * time.Hour), Valid: true})
	require.NoError(t, err)

	assert.EqualValues(t, 2, restarted)
	startedToday := func(id uuid.UUID) bool {
		address, err := f.q.GetIPAddress(f.ctx, id)
		require.NoError(t, err)
		return time.Since(address.WarmupStartedAt.Time) < time.Hour
	}
	assert.True(t, startedToday(idle))
	assert.True(t, startedToday(pausedIdle), "a paused IP resumes on day 1")
	assert.False(t, startedToday(sentRecently))
	assert.False(t, startedToday(startedRecently))
	assert.False(t, startedToday(noSteps), "a pool without steps has nothing to restart")
}

// Activation starts an IP's warmup once; leaving its pool clears it.
func TestIntegrationIPAddressWarmupStartsOnFirstActivation(t *testing.T) {
	f := newWarmupFixture(t)
	poolID := f.newPool(t, "pool", nil)
	f.addIP(t, poolID, "active", days(0)) // an active pool keeps an active IP
	addressID := f.addIP(t, poolID, "paused", nil)

	active, err := f.q.UpdateIPAddressStatus(f.ctx, db.UpdateIPAddressStatusParams{ID: addressID, Status: "active"})
	require.NoError(t, err)
	require.True(t, active.WarmupStartedAt.Valid)
	first := active.WarmupStartedAt.Time

	_, err = f.q.UpdateIPAddressStatus(f.ctx, db.UpdateIPAddressStatusParams{ID: addressID, Status: "paused", PauseReason: new("test")})
	require.NoError(t, err)
	again, err := f.q.UpdateIPAddressStatus(f.ctx, db.UpdateIPAddressStatusParams{ID: addressID, Status: "active"})
	require.NoError(t, err)
	assert.True(t, first.Equal(again.WarmupStartedAt.Time), "a resume keeps the warmup start")

	_, err = f.q.UpdateIPAddressStatus(f.ctx, db.UpdateIPAddressStatusParams{ID: addressID, Status: "paused", PauseReason: new("test")})
	require.NoError(t, err)
	cleared, err := f.q.ClearIPAddressPool(f.ctx, db.ClearIPAddressPoolParams{ID: addressID, PoolID: &poolID})
	require.NoError(t, err)
	assert.False(t, cleared.WarmupStartedAt.Valid, "a new pool starts a new warmup")
}

func TestIntegrationRelayPoolHasNoWarmupSteps(t *testing.T) {
	f := newWarmupFixture(t)
	_, err := f.pool.Exec(f.ctx,
		`INSERT INTO ip_pools (name, stream_type, warmup_steps) VALUES ('relay', 'relay', '[{"day":1,"daily_cap":50}]')`)
	require.ErrorContains(t, err, "ip_pools_relay_warmup_check")
}
