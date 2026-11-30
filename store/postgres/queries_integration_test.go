//go:build integration

package postgres_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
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
