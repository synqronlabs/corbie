//go:build integration

package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"corbie.sh/config"
)

func TestIntegrationConcurrentMigrationsCreateReplicatedSchema(t *testing.T) {
	ctx := context.Background()
	dsn := newReplicatedClickHouseDSN(t)
	locker := newFakeLocker()
	cfg := config.ClickHouse{Database: "mxraven"}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			errs <- Up(ctx, dsn, cfg, locker)
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	opts, err := clickhouse.ParseDSN(dsn)
	require.NoError(t, err)
	conn, err := clickhouse.Open(opts)
	require.NoError(t, err)
	defer conn.Close() //nolint:errcheck
	require.NoError(t, Verify(ctx, conn, cfg.Database))

	for _, table := range []string{versionTable, "mail_events", "mail_event_hashes"} {
		var engine string
		require.NoError(t, conn.QueryRow(ctx,
			"SELECT engine FROM system.tables WHERE database = ? AND name = ?",
			cfg.Database, table,
		).Scan(&engine))
		if table == versionTable {
			assert.Equal(t, "ReplicatedMergeTree", engine)
		} else {
			assert.Equal(t, "ReplicatedReplacingMergeTree", engine)
		}
	}

	var applied uint64
	require.NoError(t, conn.QueryRow(ctx,
		"SELECT count() FROM mxraven.goose_db_version WHERE version_id = ? AND is_applied = 1",
		LatestVersion,
	).Scan(&applied))
	assert.Equal(t, uint64(1), applied)

	require.NoError(t, Up(ctx, dsn, cfg, locker))
	var appliedAfterRetry uint64
	require.NoError(t, conn.QueryRow(ctx,
		"SELECT count() FROM mxraven.goose_db_version WHERE version_id = ? AND is_applied = 1",
		LatestVersion,
	).Scan(&appliedAfterRetry))
	assert.Equal(t, applied, appliedAfterRetry)

	require.NoError(t, conn.Exec(ctx, "CREATE DATABASE partial ENGINE = Replicated('/clickhouse/databases/partial', '01', 'test-1')"))
	// Build the fixture from the v1 contract instead of copying the latest table,
	// which gains columns as new migrations are added.
	v1Columns := make([]string, 0, len(expectedColumnsV1["mail_events"]))
	for _, column := range expectedColumnsV1["mail_events"] {
		definition := quoteIdent(column.name) + " " + column.typeName
		if column.defaultKind != "" {
			definition += " " + column.defaultKind + " " + column.defaultExpression
		}
		v1Columns = append(v1Columns, definition)
	}
	require.NoError(t, conn.Exec(ctx, fmt.Sprintf(`CREATE TABLE partial.mail_events (%s)
ENGINE = ReplicatedReplacingMergeTree(schema_version)
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, event_id)
TTL occurred_at + INTERVAL 730 DAY`, strings.Join(v1Columns, ", "))))
	require.NoError(t, Up(ctx, dsn, config.ClickHouse{Database: "partial"}, locker))
	require.NoError(t, Verify(ctx, conn, "partial"))

	require.NoError(t, conn.Exec(ctx, "CREATE DATABASE legacy ENGINE = Replicated('/clickhouse/databases/legacy', '01', 'test-1')"))
	require.NoError(t, conn.Exec(ctx, "CREATE TABLE legacy.mail_events (event_id UUID) ENGINE = MergeTree ORDER BY event_id"))
	err = Up(ctx, dsn, config.ClickHouse{Database: "legacy"}, locker)
	require.Error(t, err)
	assert.ErrorContains(t, err, "fresh install requires an empty ledger schema")
	require.NoError(t, conn.Exec(ctx, "CREATE DATABASE legacy_view ENGINE = Replicated('/clickhouse/databases/legacy_view', '01', 'test-1')"))
	require.NoError(t, conn.Exec(ctx, "CREATE VIEW legacy_view.mail_event_hashes_body_mv AS SELECT 1 AS body_sha256"))
	err = Up(ctx, dsn, config.ClickHouse{Database: "legacy_view"}, locker)
	require.Error(t, err)
	assert.ErrorContains(t, err, "fresh install requires an empty ledger schema")

	require.NoError(t, conn.Exec(ctx, "CREATE DATABASE malformed ENGINE = Replicated('/clickhouse/databases/malformed', '01', 'test-1')"))
	require.NoError(t, conn.Exec(ctx, "CREATE TABLE malformed.mail_events (tenant_id UUID, event_id UUID, occurred_at DateTime64(3, 'UTC'), schema_version UInt32) ENGINE = ReplicatedReplacingMergeTree(schema_version) PARTITION BY toYYYYMM(occurred_at) ORDER BY (tenant_id, event_id)"))
	require.NoError(t, conn.Exec(ctx, `CREATE TABLE malformed.goose_db_version
(
    version_id Int64,
    is_applied UInt8,
    date Date DEFAULT now(),
    tstamp DateTime DEFAULT now()
)
ENGINE = ReplicatedMergeTree
ORDER BY (date, tstamp, version_id)`))
	require.NoError(t, conn.Exec(ctx, "INSERT INTO malformed.goose_db_version (version_id, is_applied) VALUES (1, 1)"))
	err = Up(ctx, dsn, config.ClickHouse{Database: "malformed"}, locker)
	require.Error(t, err)
	assert.ErrorContains(t, err, "schema objects do not match version 1")

	require.NoError(t, conn.Exec(ctx, "DROP VIEW mxraven.mail_event_hashes_body_mv"))
	err = Verify(ctx, conn, cfg.Database)
	require.Error(t, err)
	assert.ErrorContains(t, err, "schema objects do not match")
}

func TestIntegrationMigrationWaitsForLock(t *testing.T) {
	ctx := context.Background()
	dsn := newReplicatedClickHouseDSN(t)
	locker := newFakeLocker()

	opts, err := clickhouse.ParseDSN(dsn)
	require.NoError(t, err)
	conn, err := clickhouse.Open(opts)
	require.NoError(t, err)
	defer conn.Close() //nolint:errcheck
	require.NoError(t, conn.Exec(ctx, "CREATE DATABASE locked ENGINE = Replicated('/clickhouse/databases/locked', '01', 'test-1')"))

	require.NoError(t, locker.Lock(ctx, nil))

	errCh := make(chan error, 1)
	go func() {
		errCh <- Up(ctx, dsn, config.ClickHouse{Database: "locked"}, locker)
	}()

	select {
	case err := <-errCh:
		require.Failf(t, "migration returned before lock release", "error: %v", err)
	case <-time.After(500 * time.Millisecond):
	}

	require.NoError(t, locker.Unlock(ctx, nil))
	require.NoError(t, <-errCh)
	require.NoError(t, Verify(ctx, conn, "locked"))
}

func newReplicatedClickHouseDSN(t testing.TB) string {
	t.Helper()
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "clickhouse/clickhouse-server:26.3-alpine",
			ExposedPorts: []string{"9000/tcp", "8123/tcp"},
			Env: map[string]string{
				"CLICKHOUSE_USER":     "dev",
				"CLICKHOUSE_PASSWORD": "dev",
			},
			Files: []testcontainers.ContainerFile{{
				Reader:            strings.NewReader(clickHouseKeeperConfig),
				ContainerFilePath: "/etc/clickhouse-server/config.d/keeper.xml",
				FileMode:          0o444,
			}},
			WaitingFor: wait.ForHTTP("/ping").
				WithPort("8123/tcp").
				WithStartupTimeout(60 * time.Second),
		},
		Started: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ctr.Terminate(ctx)) })
	host, err := ctr.Host(ctx)
	require.NoError(t, err)
	port, err := ctr.MappedPort(ctx, "9000/tcp")
	require.NoError(t, err)
	dsn := fmt.Sprintf("clickhouse://dev:dev@%s:%s", host, port.Port())

	opts, err := clickhouse.ParseDSN(dsn)
	require.NoError(t, err)
	conn, err := clickhouse.Open(opts)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	require.Eventually(t, func() bool {
		return conn.Exec(ctx, "CREATE DATABASE mxraven ENGINE = Replicated('/clickhouse/databases/mxraven', '01', 'test-1')") == nil
	}, 30*time.Second, 500*time.Millisecond)
	return dsn
}

const clickHouseKeeperConfig = `
<clickhouse>
  <keeper_server>
    <tcp_port>9181</tcp_port>
    <server_id>1</server_id>
    <log_storage_path>/var/lib/clickhouse/coordination/log</log_storage_path>
    <snapshot_storage_path>/var/lib/clickhouse/coordination/snapshots</snapshot_storage_path>
    <coordination_settings>
      <operation_timeout_ms>10000</operation_timeout_ms>
      <session_timeout_ms>30000</session_timeout_ms>
    </coordination_settings>
    <raft_configuration>
      <server>
        <id>1</id>
        <hostname>localhost</hostname>
        <port>9234</port>
      </server>
    </raft_configuration>
  </keeper_server>
  <zookeeper>
    <node><host>localhost</host><port>9181</port></node>
  </zookeeper>
  <macros>
    <shard>01</shard>
    <replica>test-1</replica>
  </macros>
  <default_replica_path>/clickhouse/tables/{shard}/{database}/{table}</default_replica_path>
  <default_replica_name>{replica}</default_replica_name>
</clickhouse>`

// fakeLocker is an in-process lock.Locker: a channel holding one token, so the
// tests serialize migrations without a lock service.
type fakeLocker struct {
	tokens chan struct{}
}

func newFakeLocker() *fakeLocker {
	locker := &fakeLocker{tokens: make(chan struct{}, 1)}
	locker.tokens <- struct{}{}
	return locker
}

// Lock takes the token, waiting until it is free.
func (l *fakeLocker) Lock(ctx context.Context, _ *sql.DB) error {
	select {
	case <-l.tokens:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Unlock returns the token.
func (l *fakeLocker) Unlock(context.Context, *sql.DB) error {
	l.tokens <- struct{}{}
	return nil
}
