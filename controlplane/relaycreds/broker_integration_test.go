// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package relaycreds_test

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	"corbie.sh/delivery/relaygrant"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

func TestIntegrationAuthorizeRelayCredentialFetch(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	agent := insertID(t, pool, `INSERT INTO edge_agents (name, status, credential_ref) VALUES ('edge-1', 'active', 'ref-1') RETURNING id`)
	revoked := insertID(t, pool, `INSERT INTO edge_agents (name, status, credential_ref) VALUES ('edge-2', 'revoked', 'ref-2') RETURNING id`)
	leasing := insertID(t, pool, `INSERT INTO tenants (slug) VALUES ('leasing') RETURNING id`)
	other := insertID(t, pool, `INSERT INTO tenants (slug) VALUES ('other') RETURNING id`)

	relayPool := newPool(t, pool, "relay", "relay", agent, "198.51.100.1")
	sharedPool := newPool(t, pool, "shared", "transactional", agent, "198.51.100.2")
	dedicated := newPool(t, pool, "dedicated", "transactional", agent, "198.51.100.3")
	leasedRelay := newPool(t, pool, "leased-relay", "relay", agent, "198.51.100.4")
	revokedPool := newPool(t, pool, "revoked", "relay", revoked, "198.51.100.5")
	elsewhere := newPool(t, pool, "elsewhere", "relay", revoked, "198.51.100.6")
	for ref, leased := range map[string]uuid.UUID{"lease-dedicated": dedicated, "lease-relay": leasedRelay} {
		_, err := pool.Exec(ctx, `INSERT INTO dedicated_ip_leases (tenant_id, pool_id, ref) VALUES ($1, $2, $3)`, leasing, leased, ref)
		require.NoError(t, err)
	}

	for _, tc := range []struct {
		name          string
		agent, tenant uuid.UUID
		pool          uuid.UUID
		holds, serves bool
	}{
		{"an unleased relay pool serves any workspace", agent, other, relayPool, true, true},
		{"a workspace's dedicated pool serves it", agent, leasing, dedicated, true, true},
		{"another workspace's dedicated pool does not", agent, other, dedicated, true, false},
		{"a leased relay pool serves only its workspace", agent, other, leasedRelay, true, false},
		{"a shared pool of another stream type does not", agent, other, sharedPool, true, false},
		{"a revoked agent holds no pool", revoked, other, revokedPool, false, true},
		{"an agent without an IP in the pool holds none", agent, other, elsewhere, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := q.AuthorizeRelayCredentialFetch(ctx, db.AuthorizeRelayCredentialFetchParams{
				AgentID: tc.agent, PoolID: &tc.pool, TenantID: tc.tenant,
			})
			require.NoError(t, err)
			assert.Equal(t, tc.holds, got.AgentHoldsPool, "agent holds pool")
			assert.Equal(t, tc.serves, got.PoolServesWorkspace, "pool serves workspace")
		})
	}
}

func TestIntegrationServeAnswersOverNATS(t *testing.T) {
	client, url := testutil.NewNATS(t)
	t.Cleanup(client.Close)
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	service, err := nats.Connect(url)
	require.NoError(t, err)
	t.Cleanup(service.Close)
	go func() { served <- f.broker.Serve(ctx, service) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-served)
	})

	agent, err := nats.Connect(url)
	require.NoError(t, err)
	t.Cleanup(agent.Close)
	data, err := proto.Marshal(f.request(t, testNow.Add(time.Hour)))
	require.NoError(t, err)
	var reply *nats.Msg
	require.Eventually(t, func() bool {
		reply, err = agent.Request(bus.RelayCredentialsSubject(f.agent), data, time.Second)
		return err == nil
	}, 10*time.Second, 100*time.Millisecond, "the broker answers")

	var resp events.RelayCredentialResponse
	require.NoError(t, proto.Unmarshal(reply.Data, &resp))
	assert.Equal(t, "smtp.relay.example", resp.GetHost())
	require.Len(t, f.auth.asks, 1)
	assert.Equal(t, f.agent, f.auth.asks[0].AgentID, "the agent is the one the subject names")

	reply, err = agent.Request(bus.RelayCredentialsSubjectPrefix+"not-an-agent", data, 5*time.Second)
	require.NoError(t, err)
	require.NoError(t, proto.Unmarshal(reply.Data, &resp))
	assert.Equal(t, relaygrant.RefusalNotAuthorized, resp.GetRefusal())
	assert.Empty(t, resp.GetPassword())
}

func insertID(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(context.Background(), sql, args...).Scan(&id))
	return id
}

func newPool(t *testing.T, pool *pgxpool.Pool, name, streamType string, agent uuid.UUID, ip string) uuid.UUID {
	t.Helper()
	id := insertID(t, pool, `INSERT INTO ip_pools (name, stream_type, status) VALUES ($1, $2, 'active') RETURNING id`, name, streamType)
	insertID(t, pool, `INSERT INTO ip_addresses (ip_address, pool_id, agent_id, ptr_hostname, fcrdns_checked_at, status)
		VALUES ($1::inet, $2, $3, $4, now(), 'active') RETURNING id`, ip, id, agent, name+".mail.example.test")
	return id
}
