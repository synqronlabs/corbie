// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package migrations_test

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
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

	require.ErrorIs(t, migrations.Verify(ctx, db), migrations.ErrPending, "an empty database needs corbie migrate")
	require.NoError(t, migrations.Up(ctx, db))
	require.NoError(t, migrations.Verify(ctx, db))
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

func TestIntegrationAPoolPausesUnlessAPublishedScriptNamesIt(t *testing.T) {
	ctx := context.Background()
	db := newDatabase(t)
	require.NoError(t, migrations.Up(ctx, db))

	var agentID, tenantID, listenerID string
	require.NoError(t, db.QueryRowContext(ctx,
		"INSERT INTO edge_agents (name, status, credential_ref) VALUES ('edge-1', 'active', 'ref') RETURNING id").Scan(&agentID))
	require.NoError(t, db.QueryRowContext(ctx,
		"INSERT INTO tenants (slug) VALUES ('acme') RETURNING id").Scan(&tenantID))
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO listeners (tenant_id, listener_type, stream_type, display_name)
		VALUES ($1, 'mta', 'transactional', 'Inbound') RETURNING id`, tenantID).Scan(&listenerID))
	activePool := func(name string) string {
		var poolID string
		require.NoError(t, db.QueryRowContext(ctx,
			"INSERT INTO ip_pools (name, stream_type, status) VALUES ($1, 'transactional', 'active') RETURNING id", name).Scan(&poolID))
		_, err := db.ExecContext(ctx, `INSERT INTO ip_addresses (ip_address, pool_id, agent_id, ptr_hostname, fcrdns_checked_at, status)
			VALUES (('192.0.2.' || (floor(random() * 250) + 1)::int)::inet, $1, $2, $3, now(), 'active')`,
			poolID, agentID, name+".mail.example.test")
		require.NoError(t, err)
		return poolID
	}

	shared := activePool("shared")
	_, err := db.ExecContext(ctx, "UPDATE ip_pools SET status = 'paused' WHERE id = $1", shared)
	require.NoError(t, err, "an active pool no script names can pause")

	named := activePool("named")
	_, err = db.ExecContext(ctx, "INSERT INTO dedicated_ip_leases (tenant_id, pool_id, ref) VALUES ($1, $2, 'dedicated')", tenantID, named)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO listener_script_dependencies (listener_id, tenant_id, kind, ref)
		VALUES ($1, $2, 'pool', 'dedicated')`, listenerID, tenantID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "UPDATE ip_pools SET status = 'paused' WHERE id = $1", named)
	require.ErrorContains(t, err, "referenced by a published routing script")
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

// 00012 dates the warmup of an IP that was already active from when it was recorded, so warmup steps
// added to its pool later do not ramp it again.
func TestIntegrationPoolWarmupDatesActiveIPsFromWhenTheyWereRecorded(t *testing.T) {
	ctx := context.Background()
	db := newDatabase(t)
	provider, err := migrations.NewProvider(db)
	require.NoError(t, err)
	_, err = provider.UpTo(ctx, 11)
	require.NoError(t, err)

	recorded := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	var agentID, poolID string
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO edge_agents (name, status, credential_ref) VALUES ('edge-1', 'active', 'U1') RETURNING id`).Scan(&agentID))
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO ip_pools (name, stream_type) VALUES ('pool', 'marketing') RETURNING id`).Scan(&poolID))
	_, err = db.ExecContext(ctx, `INSERT INTO ip_addresses
		(ip_address, agent_id, ptr_hostname, fcrdns_checked_at, pool_id, status, created_at)
		VALUES ('203.0.113.1', $1, 'mta.example.test', now(), $2, 'active', $3),
		       ('203.0.113.2', $1, 'mta.example.test', now(), $2, 'provisioning', $3)`, agentID, poolID, recorded)
	require.NoError(t, err)

	require.NoError(t, migrations.Up(ctx, db))

	var active, provisioning sql.NullTime
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT warmup_started_at FROM ip_addresses WHERE ip_address = '203.0.113.1'`).Scan(&active))
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT warmup_started_at FROM ip_addresses WHERE ip_address = '203.0.113.2'`).Scan(&provisioning))
	assert.True(t, recorded.Equal(active.Time))
	assert.False(t, provisioning.Valid, "an IP that never sent starts its warmup when it becomes active")
}

// referencedResources creates, for each kind a routing script can declare, one usable resource named
// "ref" in the tenant, and returns the statement that deletes it. A new kind fails the test below
// until it is added here, so no declared resource ships without a deletion guard.
var referencedResources = map[string]struct{ create, remove string }{
	"forward": {
		create: `INSERT INTO smtp_forward_destinations
			(tenant_id, destination_ref, display_name, email_address, verification_status, verification_method, verified_at)
			VALUES ($1, 'ref', 'Ref', 'ops@example.test', 'verified', 'email', now())`,
		remove: "DELETE FROM smtp_forward_destinations WHERE tenant_id = $1 AND destination_ref = 'ref'",
	},
	"relay": {
		create: `INSERT INTO smtp_relays (tenant_id, relay_ref, display_name, vault_path)
			VALUES ($1, 'ref', 'Ref', 'relay/ref')`,
		remove: "DELETE FROM smtp_relays WHERE tenant_id = $1 AND relay_ref = 'ref'",
	},
	"storage": {
		create: `INSERT INTO storage_integrations (tenant_id, storage_ref, display_name, vault_path)
			VALUES ($1, 'ref', 'Ref', 'storage/ref')`,
		remove: "DELETE FROM storage_integrations WHERE tenant_id = $1 AND storage_ref = 'ref'",
	},
	"endpoint": {
		create: `INSERT INTO webhook_endpoints (tenant_id, webhook_ref, display_name, target_url, signing_kid, vault_path)
			VALUES ($1, 'ref', 'Ref', 'https://hooks.example.test', 'kid', 'webhook/ref')`,
		remove: "DELETE FROM webhook_endpoints WHERE tenant_id = $1 AND webhook_ref = 'ref'",
	},
	"template": {
		create: `INSERT INTO auto_reply_templates (tenant_id, template_ref, display_name, from_address, subject, text_body, is_active)
			VALUES ($1, 'ref', 'Ref', 'noreply@example.test', 'Away', 'Away', TRUE)`,
		remove: "DELETE FROM auto_reply_templates WHERE tenant_id = $1 AND template_ref = 'ref'",
	},
	"pool": {
		create: `WITH agent AS (
				INSERT INTO edge_agents (name, status, credential_ref) VALUES ('edge-1', 'active', 'cred') RETURNING id
			), pool AS (
				INSERT INTO ip_pools (name, stream_type, status) VALUES ('dedicated', 'transactional', 'active') RETURNING id
			), address AS (
				INSERT INTO ip_addresses (ip_address, pool_id, agent_id, ptr_hostname, fcrdns_checked_at, status)
				SELECT '192.0.2.10', pool.id, agent.id, 'mta.example.test', now(), 'active' FROM pool, agent
			)
			INSERT INTO dedicated_ip_leases (tenant_id, pool_id, ref) SELECT $1, pool.id, 'ref' FROM pool`,
		remove: "DELETE FROM dedicated_ip_leases WHERE tenant_id = $1 AND ref = 'ref'",
	},
	"sets": {
		create: "INSERT INTO recipient_sets (tenant_id, set_ref) VALUES ($1, 'ref')",
		remove: "DELETE FROM recipient_sets WHERE tenant_id = $1 AND set_ref = 'ref'",
	},
}

// Every kind a published script can declare is protected from deletion while it is declared, and
// can be deleted once no published script declares it.
func TestIntegrationADeclaredResourceCannotBeDeleted(t *testing.T) {
	ctx := context.Background()
	db := newDatabase(t)
	require.NoError(t, migrations.Up(ctx, db))

	var kindCheck string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conname = 'listener_script_dependencies_kind_check'`).Scan(&kindCheck))
	kinds := regexp.MustCompile(`'([a-z]+)'::character varying`).FindAllStringSubmatch(kindCheck, -1)
	require.NotEmpty(t, kinds)

	for _, match := range kinds {
		kind := match[1]
		t.Run(kind, func(t *testing.T) {
			resource, ok := referencedResources[kind]
			require.True(t, ok, "add the %q kind to referencedResources", kind)

			var tenantID, listenerID string
			require.NoError(t, db.QueryRowContext(ctx,
				"INSERT INTO tenants (slug) VALUES ($1) RETURNING id", "t-"+kind).Scan(&tenantID))
			require.NoError(t, db.QueryRowContext(ctx,
				`INSERT INTO listeners (tenant_id, listener_type, stream_type, display_name)
				VALUES ($1, 'mta', 'transactional', 'Inbound') RETURNING id`, tenantID).Scan(&listenerID))
			_, err := db.ExecContext(ctx, resource.create, tenantID)
			require.NoError(t, err)

			_, err = db.ExecContext(ctx, `INSERT INTO listener_script_dependencies (listener_id, tenant_id, kind, ref)
				VALUES ($1, $2, $3, 'ref')`, listenerID, tenantID, kind)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, resource.remove, tenantID)
			require.ErrorContains(t, err, "referenced by a published routing script")

			_, err = db.ExecContext(ctx, "DELETE FROM listener_script_dependencies WHERE listener_id = $1", listenerID)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, resource.remove, tenantID)
			require.NoError(t, err, "a resource no published script declares can be deleted")
		})
	}
}

// A script cannot be published naming a recipient set the workspace does not have, and a declared
// set may be emptied.
func TestIntegrationADeclaredRecipientSetMustExistAndMayBeEmptied(t *testing.T) {
	ctx := context.Background()
	db := newDatabase(t)
	require.NoError(t, migrations.Up(ctx, db))

	var tenantID, listenerID, setID string
	require.NoError(t, db.QueryRowContext(ctx,
		"INSERT INTO tenants (slug) VALUES ('acme') RETURNING id").Scan(&tenantID))
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO listeners (tenant_id, listener_type, stream_type, display_name)
		VALUES ($1, 'mta', 'transactional', 'Inbound') RETURNING id`, tenantID).Scan(&listenerID))
	declare := `INSERT INTO listener_script_dependencies (listener_id, tenant_id, kind, ref)
		VALUES ($1, $2, 'sets', 'vip')`

	_, err := db.ExecContext(ctx, declare, listenerID, tenantID)
	require.ErrorContains(t, err, "script dependency sets vip is unavailable")

	require.NoError(t, db.QueryRowContext(ctx,
		"INSERT INTO recipient_sets (tenant_id, set_ref) VALUES ($1, 'vip') RETURNING id", tenantID).Scan(&setID))
	_, err = db.ExecContext(ctx,
		"INSERT INTO recipient_set_members (recipient_set_id, email_address) VALUES ($1, 'ceo@example.test')", setID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, declare, listenerID, tenantID)
	require.NoError(t, err)

	_, err = db.ExecContext(ctx, "DELETE FROM recipient_set_members WHERE recipient_set_id = $1", setID)
	require.NoError(t, err, "a declared set may be emptied")
}

// 00014 drops the per-IP warmup schedule schema, and its down migration recreates it empty so an
// image before #124 can run again.
func TestIntegrationTheOldWarmupScheduleSchemaIsDroppedAndRestoredEmpty(t *testing.T) {
	ctx := context.Background()
	db := newDatabase(t)
	require.NoError(t, migrations.Up(ctx, db))

	oldSchema := `SELECT
		to_regclass('warmup_schedules') IS NOT NULL,
		(SELECT count(*) FROM information_schema.columns WHERE table_name = 'ip_addresses'
			AND column_name IN ('warmup_schedule_id', 'warmup_idle_through'))`
	var table bool
	var columns int
	require.NoError(t, db.QueryRowContext(ctx, oldSchema).Scan(&table, &columns))
	assert.False(t, table)
	assert.Zero(t, columns)

	provider, err := migrations.NewProvider(db)
	require.NoError(t, err)
	_, err = provider.DownTo(ctx, 13)
	require.NoError(t, err)
	require.NoError(t, db.QueryRowContext(ctx, oldSchema).Scan(&table, &columns))
	assert.True(t, table)
	assert.Equal(t, 2, columns)

	// The previous image's placement still works against the restored schema.
	var scheduleID string
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO warmup_schedules (name, steps) VALUES ('ramp', '[{"day": 1, "daily_cap": 50}]') RETURNING id`).
		Scan(&scheduleID))
	_, err = db.ExecContext(ctx,
		`INSERT INTO ip_addresses (ip_address, warmup_schedule_id, warmup_idle_through) VALUES ('192.0.2.10', $1, now())`,
		scheduleID)
	require.NoError(t, err)

	require.NoError(t, migrations.Up(ctx, db), "the drop applies again over restored rows")
}
