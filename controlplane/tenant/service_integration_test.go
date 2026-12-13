// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package tenant_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

// closings records the workspaces the lifecycle hook was told closed.
type closings struct{ closed []string }

func (c *closings) Closed(_ context.Context, t tenant.Tenant) error {
	c.closed = append(c.closed, t.Slug)
	return errors.New("the hook's failure is logged, not returned")
}

type fixture struct {
	svc    *tenant.Service
	pool   *pgxpool.Pool
	bucket jetstream.KeyValue
	hook   *closings
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	nc := testutil.NewNATSClient(t)
	bucket, err := nc.JetStream().CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bus.EdgeHoldsBucket})
	require.NoError(t, err)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	hook := &closings{}
	svc, err := tenant.NewService(tenant.Options{
		Store: db.New(pool), Tx: tx, Bucket: bucket, Lifecycle: hook, Logger: slog.New(slog.DiscardHandler),
		Clock: func() time.Time { return time.UnixMilli(1_800_000_000_000) },
	})
	require.NoError(t, err)
	return fixture{svc: svc, pool: pool, bucket: bucket, hook: hook}
}

// published is the edge agents' view of a workspace's holds; nil when the workspace has no entry.
func (f fixture) published(t *testing.T, id uuid.UUID) *events.TenantHolds {
	t.Helper()
	entry, err := f.bucket.Get(context.Background(), bus.HoldKey(id))
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return nil
	}
	require.NoError(t, err)
	var holds events.TenantHolds
	require.NoError(t, proto.Unmarshal(entry.Value(), &holds))
	return &holds
}

func (f fixture) events(t *testing.T, id uuid.UUID) []string {
	t.Helper()
	rows, err := f.pool.Query(context.Background(),
		`SELECT owner || ':' || scope || ':' || action || ':' || actor FROM tenant_hold_events WHERE tenant_id = $1 ORDER BY created_at, id`, id)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var event string
		require.NoError(t, rows.Scan(&event))
		out = append(out, event)
	}
	require.NoError(t, rows.Err())
	return out
}

func operatorHold(slug, scope, reason string) tenant.HoldChange {
	return tenant.HoldChange{Slug: slug, Scope: scope, Owner: tenant.OperatorOwner, Reason: reason, Actor: "operator"}
}

func TestIntegrationCreateAndList(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, slug := range []string{"bravo", "alpha", "charlie"} {
		created, err := f.svc.Create(ctx, slug)
		require.NoError(t, err)
		assert.Equal(t, tenant.Active, created.State)
	}
	_, err := f.svc.Create(ctx, "alpha")
	require.ErrorIs(t, err, tenant.ErrSlugTaken)

	page, err := api.ParsePage(2, "", "platform-tenants", 2, false)
	require.NoError(t, err)
	rows, err := f.svc.List(ctx, page)
	require.NoError(t, err)
	require.Len(t, rows, 3, "a page reads one row past its size, for Paginate")
	assert.Equal(t, "alpha", rows[0].Slug)
}

func TestIntegrationTheOperatorsHoldReachesTheEdge(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme, err := f.svc.Create(ctx, "acme")
	require.NoError(t, err)

	hold, err := f.svc.SetHold(ctx, operatorHold("acme", "outbound", "bounces"))
	require.NoError(t, err)
	assert.Equal(t, tenant.OperatorOwner, hold.Owner)
	published := f.published(t, acme.ID)
	require.NotNil(t, published)
	assert.True(t, published.GetOutbound())
	assert.False(t, published.GetAccess())
	assert.Equal(t, int64(1_800_000_000_000), published.GetUpdatedAtUnixMs())

	hold, err = f.svc.SetHold(ctx, operatorHold("acme", "outbound", "complaints"))
	require.NoError(t, err, "setting the hold again is safe")
	assert.Equal(t, "complaints", hold.Reason)

	abuse := tenant.HoldChange{Slug: "acme", Scope: "outbound", Owner: "abuse", Reason: "spam", Actor: "abuse"}
	_, err = f.svc.SetHold(ctx, abuse)
	require.NoError(t, err)
	require.NoError(t, f.svc.ReleaseHold(ctx, operatorHold("acme", "outbound", "")))
	assert.True(t, f.published(t, acme.ID).GetOutbound(), "another owner's hold keeps the scope held")

	holds, err := f.svc.Holds(ctx, "acme")
	require.NoError(t, err)
	require.Len(t, holds, 1)
	assert.Equal(t, "abuse", holds[0].Owner)

	require.NoError(t, f.svc.ReleaseHold(ctx, abuse))
	require.NoError(t, f.svc.ReleaseHold(ctx, operatorHold("acme", "outbound", "")), "releasing again is safe and republishes")
	assert.Nil(t, f.published(t, acme.ID), "a workspace with no hold has no entry")

	assert.Equal(t, []string{
		"operator:outbound:set:operator", "operator:outbound:set:operator", "abuse:outbound:set:abuse",
		"operator:outbound:released:operator", "abuse:outbound:released:abuse",
	}, f.events(t, acme.ID))
}

func TestIntegrationClosingReleasesHoldsAndTellsTheHookOnce(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme, err := f.svc.Create(ctx, "acme")
	require.NoError(t, err)
	_, err = f.svc.SetHold(ctx, operatorHold("acme", "access", "investigation"))
	require.NoError(t, err)

	closed, err := f.svc.Close(ctx, "acme", "operator")
	require.NoError(t, err, "the hook's error does not fail the close")
	assert.Equal(t, tenant.Closed, closed.State)
	require.NotNil(t, closed.ClosedAt)
	assert.Nil(t, f.published(t, acme.ID), "closing releases the holds at the edge")
	held, err := f.svc.Held(ctx, acme.ID)
	require.NoError(t, err)
	assert.Equal(t, tenant.Held{}, held)
	assert.Equal(t, []string{"operator:access:set:operator", "operator:access:released:operator"}, f.events(t, acme.ID))

	again, err := f.svc.Close(ctx, "acme", "operator")
	require.NoError(t, err, "closing a closed workspace returns it")
	assert.Equal(t, closed.ClosedAt, again.ClosedAt)
	assert.Equal(t, []string{"acme"}, f.hook.closed, "the hook hears of a close once")

	_, err = f.svc.Close(ctx, "nobody", "operator")
	require.ErrorIs(t, err, tenant.ErrNotFound)
	_, err = f.svc.Holds(ctx, "nobody")
	require.ErrorIs(t, err, tenant.ErrNotFound)
}
