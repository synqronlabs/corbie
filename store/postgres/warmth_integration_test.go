//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

// A pool's effective weight is its weight times the average warmth of its active IPs, an IP's
// warmth being its cap today over its schedule's final cap, never below 5% of the weight.
func TestIntegrationPoolEffectiveWeightFollowsWarmth(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	var agentID, scheduleID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO edge_agents (name, status, credential_ref) VALUES ('edge-1', 'active', 'U1') RETURNING id`).Scan(&agentID))
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO warmup_schedules (name, steps)
		VALUES ('ramp', '[{"day":1,"daily_cap":50},{"day":3,"daily_cap":250},{"day":8,"daily_cap":1000}]') RETURNING id`).Scan(&scheduleID))
	newPool := func(name string) uuid.UUID {
		var id uuid.UUID
		require.NoError(t, pool.QueryRow(ctx,
			`INSERT INTO ip_pools (name, stream_type, status, weight) VALUES ($1, 'marketing', 'active', 100) RETURNING id`, name).Scan(&id))
		return id
	}
	octet := 0
	addIP := func(poolID uuid.UUID, status string, schedule *uuid.UUID, startedDaysAgo *int) {
		octet++
		var started pgtype.Timestamptz
		if startedDaysAgo != nil {
			started = pgtype.Timestamptz{Time: time.Now().Add(-time.Duration(*startedDaysAgo)*24*time.Hour - time.Hour), Valid: true}
		}
		pause := (*string)(nil)
		if status == "paused" {
			reason := "test"
			pause = &reason
		}
		_, err := pool.Exec(ctx, `INSERT INTO ip_addresses
			(ip_address, agent_id, ptr_hostname, fcrdns_checked_at, pool_id, status, pause_reason, warmup_schedule_id, warmup_started_at)
			VALUES ($1::inet, $2, 'mta.example.test', now(), $3, $4, $5, $6, $7)`,
			fmt.Sprintf("203.0.113.%d", octet), agentID, poolID, status, pause, schedule, started)
		require.NoError(t, err)
	}
	days := func(n int) *int { return &n }

	warm := newPool("warm")
	addIP(warm, "active", nil, nil)

	ramping := newPool("ramping")
	addIP(ramping, "active", &scheduleID, days(3))  // day 4: 250 of 1000
	addIP(ramping, "active", &scheduleID, days(10)) // day 11: 1000 of 1000
	addIP(ramping, "paused", &scheduleID, days(0))  // paused: not counted

	fresh := newPool("fresh")
	addIP(fresh, "active", &scheduleID, days(0)) // day 1: 50 of 1000, under the floor

	rows, err := q.ListIPPoolsByStreamType(ctx, "marketing")
	require.NoError(t, err)
	weights := make(map[uuid.UUID]float64, len(rows))
	for _, row := range rows {
		weights[row.IpPool.ID] = row.EffectiveWeight
		assert.EqualValues(t, 100, row.IpPool.Weight, "the stored weight is unchanged")
	}
	assert.InDelta(t, 100, weights[warm], 1e-9, "an IP with no schedule is warm")
	assert.InDelta(t, 62.5, weights[ramping], 1e-9, "the average of 25% and 100%")
	assert.InDelta(t, 5, weights[fresh], 1e-9, "5% (50 of 1000) is the floor")

	var tenantID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO tenants (slug) VALUES ('lessee') RETURNING id`).Scan(&tenantID))
	_, err = pool.Exec(ctx, `INSERT INTO dedicated_ip_leases (tenant_id, pool_id, ref) VALUES ($1, $2, 'main')`, tenantID, ramping)
	require.NoError(t, err)
	leased, err := q.ListLeasedIPPoolsForStreamType(ctx, db.ListLeasedIPPoolsForStreamTypeParams{TenantID: tenantID, StreamType: "marketing"})
	require.NoError(t, err)
	require.Len(t, leased, 1)
	assert.InDelta(t, 62.5, leased[0].EffectiveWeight, 1e-9)
	assert.True(t, leased[0].Eligible)
}

// A step-back applies only while the row still holds what the scheduler read.
func TestIntegrationStepBackIdleIPAddressIsConditional(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	var scheduleID, addressID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO warmup_schedules (name, steps)
		VALUES ('ramp', '[{"day":1,"daily_cap":50}]') RETURNING id`).Scan(&scheduleID))
	started := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sent := started.Add(48 * time.Hour)
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO ip_addresses (ip_address, warmup_schedule_id, warmup_started_at, last_sent_at)
		VALUES ('203.0.113.1', $1, $2, $3) RETURNING id`, scheduleID, started, sent).Scan(&addressID))

	rows, err := q.ListWarmingIPAddresses(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	row := rows[0]
	stamp := func(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
	params := db.StepBackIdleIPAddressParams{
		ID: addressID, NewStartedAt: stamp(started.Add(400 * time.Hour)), IdleThrough: stamp(sent.Add(336 * time.Hour)),
		StartedAt: row.WarmupStartedAt, PreviousIdleThrough: row.WarmupIdleThrough, LastSentAt: row.LastSentAt,
	}

	_, err = pool.Exec(ctx, `UPDATE ip_addresses SET last_sent_at = $2 WHERE id = $1`, addressID, sent.Add(time.Hour))
	require.NoError(t, err)
	changed, err := q.StepBackIdleIPAddress(ctx, params)
	require.NoError(t, err)
	assert.Zero(t, changed, "a send after the read wins")

	params.LastSentAt = stamp(sent.Add(time.Hour))
	changed, err = q.StepBackIdleIPAddress(ctx, params)
	require.NoError(t, err)
	assert.EqualValues(t, 1, changed)
	changed, err = q.StepBackIdleIPAddress(ctx, params)
	require.NoError(t, err)
	assert.Zero(t, changed, "the same step-back does not apply twice")
}
