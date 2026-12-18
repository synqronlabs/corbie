// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package egresspool_test

import (
	"context"
	"sync/atomic"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/egresspool"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

func TestIntegrationChooseAgainstTheSchema(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	agent := insertID(t, pool, `INSERT INTO edge_agents (name, status, credential_ref) VALUES ('edge-1', 'active', 'ref') RETURNING id`)
	leasing := insertID(t, pool, `INSERT INTO tenants (slug) VALUES ('leasing') RETURNING id`)
	other := insertID(t, pool, `INSERT INTO tenants (slug) VALUES ('other') RETURNING id`)

	shared := newPool(t, pool, agent, "shared", "active", true)
	newPool(t, pool, agent, "shared-paused", "paused", true)
	newPool(t, pool, agent, "shared-no-ip", "active", false)
	dedicated := newPool(t, pool, agent, "dedicated", "active", true)
	lease(t, pool, leasing, dedicated)

	got, err := egresspool.Choose(ctx, q, other, egresspool.StreamTypeTransactional, "r@example.test")
	require.NoError(t, err)
	assert.Equal(t, shared, got.ID, "a workspace without a lease sends from the eligible shared pool")

	got, err = egresspool.Choose(ctx, q, leasing, egresspool.StreamTypeTransactional, "r@example.test")
	require.NoError(t, err)
	assert.Equal(t, dedicated, got.ID, "a leasing workspace sends from its pool")

	_, err = pool.Exec(ctx, `UPDATE ip_pools SET status = 'paused' WHERE id = $1`, dedicated)
	require.NoError(t, err)
	_, err = egresspool.Choose(ctx, q, leasing, egresspool.StreamTypeTransactional, "r@example.test")
	require.ErrorIs(t, err, egresspool.ErrLeasedPoolsUnavailable, "a paused lease never falls back to shared IPs")

	got, err = egresspool.Choose(ctx, q, leasing, egresspool.StreamTypeMarketing, "r@example.test")
	require.ErrorIs(t, err, egresspool.ErrNoEligibleIPPools, "no marketing pool exists: %v", got)

	relay := insertID(t, pool, `INSERT INTO ip_pools (name, stream_type, status) VALUES ('relay', 'relay', 'active') RETURNING id`)
	insertID(t, pool, `INSERT INTO ip_addresses (ip_address, pool_id, agent_id, ptr_hostname, fcrdns_checked_at, status)
		VALUES ('198.51.100.7', $1, $2, 'relay.mail.example.test', now(), 'active') RETURNING id`, relay, agent)
	got, err = egresspool.Choose(ctx, q, other, egresspool.StreamTypeRelay, "r@example.test")
	require.NoError(t, err)
	assert.Equal(t, relay, got.ID, "a relay goes to a relay pool")
}

func insertID(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(context.Background(), sql, args...).Scan(&id))
	return id
}

// nextTestIP numbers the IPs newPool inserts. A random host number collided often enough among a
// few pools to fail the unique constraint on ip_address.
var nextTestIP atomic.Int32

// newPool inserts a transactional pool, with one active IP when withIP is set.
func newPool(t *testing.T, pool *pgxpool.Pool, agent uuid.UUID, name, status string, withIP bool) uuid.UUID {
	t.Helper()
	id := insertID(t, pool, `INSERT INTO ip_pools (name, stream_type, status) VALUES ($1, 'transactional', $2) RETURNING id`, name, status)
	if withIP {
		insertID(t, pool, `INSERT INTO ip_addresses (ip_address, pool_id, agent_id, ptr_hostname, fcrdns_checked_at, status)
			VALUES (('192.0.2.' || $4::int)::inet, $1, $2, $3, now(), 'active') RETURNING id`,
			id, agent, name+".mail.example.test", nextTestIP.Add(1))
	}
	return id
}

func lease(t *testing.T, pool *pgxpool.Pool, tenant, ipPool uuid.UUID) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO dedicated_ip_leases (tenant_id, pool_id, ref) VALUES ($1, $2, 'lease-1')`, tenant, ipPool)
	require.NoError(t, err)
}
