//go:build integration

package postgres_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

func TestIntegrationGetTenantHoldsReadsEachScope(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	newTenant := func(slug string) uuid.UUID {
		var id uuid.UUID
		require.NoError(t, pool.QueryRow(ctx, `INSERT INTO tenants (slug) VALUES ($1) RETURNING id`, slug).Scan(&id))
		return id
	}
	hold := func(tenantID uuid.UUID, scope, owner string) {
		_, err := pool.Exec(ctx, `INSERT INTO tenant_holds (tenant_id, scope, owner, reason, set_by)
			VALUES ($1, $2, $3, 'test', 'operator')`, tenantID, scope, owner)
		require.NoError(t, err)
	}

	free := newTenant("free")
	outbound := newTenant("outbound")
	hold(outbound, "outbound", "abuse")
	both := newTenant("both")
	hold(both, "access", "operator")
	hold(both, "access", "cloud")
	hold(both, "outbound", "cloud")

	for _, tc := range []struct {
		name   string
		tenant uuid.UUID
		want   db.GetTenantHoldsRow
	}{
		{"no hold", free, db.GetTenantHoldsRow{}},
		{"outbound only", outbound, db.GetTenantHoldsRow{Outbound: true}},
		{"both scopes, two owners of one", both, db.GetTenantHoldsRow{Access: true, Outbound: true}},
		{"unknown tenant", uuid.New(), db.GetTenantHoldsRow{}},
	} {
		got, err := q.GetTenantHolds(ctx, tc.tenant)
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.want, got, tc.name)
	}

	tenant, err := q.GetTenant(ctx, free)
	require.NoError(t, err)
	assert.Equal(t, "free", tenant.Slug)
}

func TestIntegrationTenantAccessHeldBySlugReadsOnlyAccess(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	for _, slug := range []string{"free", "outbound", "held"} {
		_, err := pool.Exec(ctx, `INSERT INTO tenants (slug) VALUES ($1)`, slug)
		require.NoError(t, err)
	}
	for slug, scope := range map[string]string{"outbound": "outbound", "held": "access"} {
		_, err := pool.Exec(ctx, `INSERT INTO tenant_holds (tenant_id, scope, owner, reason, set_by)
			SELECT id, $2, 'operator', 'test', 'operator' FROM tenants WHERE slug = $1`, slug, scope)
		require.NoError(t, err)
	}

	for slug, want := range map[string]bool{"free": false, "outbound": false, "held": true, "unknown": false} {
		got, err := q.TenantAccessHeldBySlug(ctx, slug)
		require.NoError(t, err, slug)
		assert.Equal(t, want, got, slug)
	}
}

func TestIntegrationTenantLifecycleQueries(t *testing.T) {
	ctx := context.Background()
	q := db.New(testutil.NewPostgresPool(t))

	for _, slug := range []string{"bravo", "alpha", "charlie"} {
		created, err := q.CreateTenant(ctx, slug)
		require.NoError(t, err)
		assert.Equal(t, "active", created.Status)
	}
	_, err := q.CreateTenant(ctx, "alpha")
	require.Error(t, err, "a slug is unique")

	first, err := q.ListTenantsPage(ctx, db.ListTenantsPageParams{RowLimit: 2})
	require.NoError(t, err)
	require.Len(t, first, 2)
	assert.Equal(t, []string{"alpha", "bravo"}, []string{first[0].Tenant.Slug, first[1].Tenant.Slug})
	_, err = q.UpsertTenantHold(ctx, db.UpsertTenantHoldParams{TenantID: first[1].Tenant.ID, Scope: "outbound", Owner: "operator", Reason: "r", SetBy: "operator"})
	require.NoError(t, err)
	rest, err := q.ListTenantsPage(ctx, db.ListTenantsPageParams{HasCursor: true, AfterSlug: first[0].Tenant.Slug, AfterID: first[0].Tenant.ID, RowLimit: 2})
	require.NoError(t, err)
	require.Len(t, rest, 2)
	assert.Equal(t, "bravo", rest[0].Tenant.Slug)
	assert.True(t, rest[0].OutboundHeld)
	assert.False(t, rest[0].AccessHeld)
	assert.Equal(t, "charlie", rest[1].Tenant.Slug)
	assert.False(t, rest[1].OutboundHeld)

	closed, err := q.CloseTenant(ctx, "bravo")
	require.NoError(t, err)
	assert.Equal(t, "closing", closed.Status)
	assert.True(t, closed.ClosingAt.Valid)
	_, err = q.CloseTenant(ctx, "bravo")
	require.ErrorIs(t, err, pgx.ErrNoRows, "a closed workspace is not closed again")

	got, err := q.GetTenantBySlug(ctx, "bravo")
	require.NoError(t, err)
	assert.Equal(t, closed.ID, got.ID)
}

func TestIntegrationTenantHoldWrites(t *testing.T) {
	ctx := context.Background()
	q := db.New(testutil.NewPostgresPool(t))
	tenant, err := q.CreateTenant(ctx, "held")
	require.NoError(t, err)

	set := func(owner, reason string) db.TenantHold {
		hold, err := q.UpsertTenantHold(ctx, db.UpsertTenantHoldParams{TenantID: tenant.ID, Scope: "outbound", Owner: owner, Reason: reason, SetBy: "operator"})
		require.NoError(t, err)
		return hold
	}
	set("operator", "first")
	updated := set("operator", "second")
	assert.Equal(t, "second", updated.Reason, "setting the hold again replaces its reason")
	set("abuse", "complaints")

	holds, err := q.ListTenantHolds(ctx, tenant.ID)
	require.NoError(t, err)
	require.Len(t, holds, 2, "one hold per owner")

	released, err := q.DeleteTenantHold(ctx, db.DeleteTenantHoldParams{TenantID: tenant.ID, Scope: "outbound", Owner: "operator"})
	require.NoError(t, err)
	require.Len(t, released, 1)
	released, err = q.DeleteTenantHold(ctx, db.DeleteTenantHoldParams{TenantID: tenant.ID, Scope: "outbound", Owner: "operator"})
	require.NoError(t, err)
	assert.Empty(t, released, "releasing again finds nothing")

	state, err := q.GetTenantHolds(ctx, tenant.ID)
	require.NoError(t, err)
	assert.True(t, state.Outbound, "another owner's hold stays")

	require.NoError(t, q.InsertTenantHoldEvent(ctx, db.InsertTenantHoldEventParams{
		TenantID: tenant.ID, Scope: "outbound", Owner: "abuse", Action: "released", Actor: "operator",
	}))
	all, err := q.ReleaseTenantHolds(ctx, tenant.ID)
	require.NoError(t, err)
	assert.Len(t, all, 1)
}
