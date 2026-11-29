//go:build integration

package migrations_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"corbie.sh/store/postgres/migrations"
)

func TestIntegrationMigrationsApplyToAnEmptyDatabase(t *testing.T) {
	ctx := context.Background()
	db := newDatabase(t)

	require.NoError(t, migrations.Up(ctx, db))
	provider, err := migrations.NewProvider(db)
	require.NoError(t, err)
	current, target, err := provider.GetVersions(ctx)
	require.NoError(t, err)
	assert.Equal(t, target, current)

	// A second run finds nothing to apply.
	require.NoError(t, migrations.Up(ctx, db))
}

func TestIntegrationConcurrentRunsApplyOnce(t *testing.T) {
	ctx := context.Background()
	db := newDatabase(t)

	errs := make(chan error, 3)
	for range 3 {
		go func() { errs <- migrations.Up(ctx, db) }()
	}
	for range 3 {
		require.NoError(t, <-errs)
	}
	var applied int
	require.NoError(t, db.QueryRowContext(ctx,
		"SELECT count(*) FROM "+migrations.VersionTable+" WHERE version_id = 1 AND is_applied").Scan(&applied))
	assert.Equal(t, 1, applied)
}

func TestIntegrationTheBaselineSeedsTheDefaultLimitProfile(t *testing.T) {
	ctx := context.Background()
	db := newDatabase(t)
	require.NoError(t, migrations.Up(ctx, db))

	// A new tenant is assigned the default profile by trigger.
	var tenantID string
	require.NoError(t, db.QueryRowContext(ctx,
		"INSERT INTO tenants (slug) VALUES ('acme') RETURNING id").Scan(&tenantID))
	var ref string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT p.profile_ref FROM tenant_limit_profiles a
		JOIN limit_profiles p ON p.id = a.profile_id WHERE a.tenant_id = $1`, tenantID).Scan(&ref))
	assert.Equal(t, "default", ref)
}

func TestIntegrationATenantClosesOnlyWithItsClosingTime(t *testing.T) {
	ctx := context.Background()
	db := newDatabase(t)
	require.NoError(t, migrations.Up(ctx, db))

	_, err := db.ExecContext(ctx, "INSERT INTO tenants (slug, status) VALUES ('acme', 'closing')")
	require.ErrorContains(t, err, "tenants_closing_state_check")
	_, err = db.ExecContext(ctx, "INSERT INTO tenants (slug, status, closing_at) VALUES ('acme', 'closing', now())")
	require.NoError(t, err)
}

func TestIntegrationAnIPIsActiveOnlyOnceItsAgentHasCheckedIt(t *testing.T) {
	ctx := context.Background()
	db := newDatabase(t)
	require.NoError(t, migrations.Up(ctx, db))

	var poolID string
	require.NoError(t, db.QueryRowContext(ctx,
		"INSERT INTO ip_pools (name, stream_type) VALUES ('shared-a', 'transactional') RETURNING id").Scan(&poolID))
	// First reported: provisioning, no pool.
	_, err := db.ExecContext(ctx, "INSERT INTO ip_addresses (ip_address) VALUES ('192.0.2.10')")
	require.NoError(t, err)
	// Active needs a pool, an agent, a PTR hostname, and an FCrDNS check.
	_, err = db.ExecContext(ctx, "UPDATE ip_addresses SET status = 'active', pool_id = $1", poolID)
	require.ErrorContains(t, err, "ip_addresses_active_check")
}

func TestIntegrationEachHoldOwnerReleasesOnlyItsOwnHold(t *testing.T) {
	ctx := context.Background()
	db := newDatabase(t)
	require.NoError(t, migrations.Up(ctx, db))

	var tenantID string
	require.NoError(t, db.QueryRowContext(ctx,
		"INSERT INTO tenants (slug) VALUES ('acme') RETURNING id").Scan(&tenantID))
	for _, owner := range []string{"operator", "abuse-desk"} {
		_, err := db.ExecContext(ctx, `INSERT INTO tenant_holds (tenant_id, scope, owner, reason, set_by)
			VALUES ($1, 'outbound', $2, 'review', 'test')`, tenantID, owner)
		require.NoError(t, err)
	}
	_, err := db.ExecContext(ctx,
		"DELETE FROM tenant_holds WHERE tenant_id = $1 AND scope = 'outbound' AND owner = 'operator'", tenantID)
	require.NoError(t, err)
	var held bool
	require.NoError(t, db.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM tenant_holds WHERE tenant_id = $1 AND scope = 'outbound')", tenantID).Scan(&held))
	assert.True(t, held, "the other owner's hold still holds the workspace")
}

// newDatabase starts Postgres and returns a database/sql handle for it.
func newDatabase(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "postgres:18-alpine",
			ExposedPorts: []string{"5432/tcp"},
			Env: map[string]string{
				"POSTGRES_USER":     "dev",
				"POSTGRES_PASSWORD": "dev",
				"POSTGRES_DB":       "corbie",
			},
			WaitingFor: wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).WithStartupTimeout(60 * time.Second),
		},
		Started: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ctr.Terminate(ctx)) })
	host, err := ctr.Host(ctx)
	require.NoError(t, err)
	port, err := ctr.MappedPort(ctx, "5432/tcp")
	require.NoError(t, err)
	db, err := sql.Open("pgx", fmt.Sprintf("postgres://dev:dev@%s:%s/corbie?sslmode=disable", host, port.Port()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.Eventually(t, func() bool { return db.PingContext(ctx) == nil }, 30*time.Second, 500*time.Millisecond)
	return db
}
