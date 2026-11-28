//go:build integration

package migrations

import (
	"context"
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
	"go.etcd.io/etcd/client/v3/concurrency"

	"corbie.sh/config"
	etcdstore "corbie.sh/dns/etcd"
)

func TestIntegrationConcurrentMigrationsCreateReplicatedSchema(t *testing.T) {
	ctx := context.Background()
	dsn := newReplicatedClickHouseDSN(t)
	etcdClient := newEtcdClient(t)
	cfg := config.ClickHouse{Database: "mxraven"}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- Up(ctx, dsn, cfg, etcdClient)
		}()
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

	require.NoError(t, Up(ctx, dsn, cfg, etcdClient))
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
	require.NoError(t, Up(ctx, dsn, config.ClickHouse{Database: "partial"}, etcdClient))
	require.NoError(t, Verify(ctx, conn, "partial"))

	require.NoError(t, conn.Exec(ctx, "CREATE DATABASE legacy ENGINE = Replicated('/clickhouse/databases/legacy', '01', 'test-1')"))
	require.NoError(t, conn.Exec(ctx, "CREATE TABLE legacy.mail_events (event_id UUID) ENGINE = MergeTree ORDER BY event_id"))
	err = Up(ctx, dsn, config.ClickHouse{Database: "legacy"}, etcdClient)
	require.Error(t, err)
	assert.ErrorContains(t, err, "fresh install requires an empty ledger schema")
	require.NoError(t, conn.Exec(ctx, "CREATE DATABASE legacy_view ENGINE = Replicated('/clickhouse/databases/legacy_view', '01', 'test-1')"))
	require.NoError(t, conn.Exec(ctx, "CREATE VIEW legacy_view.mail_event_hashes_body_mv AS SELECT 1 AS body_sha256"))
	err = Up(ctx, dsn, config.ClickHouse{Database: "legacy_view"}, etcdClient)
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
	err = Up(ctx, dsn, config.ClickHouse{Database: "malformed"}, etcdClient)
	require.Error(t, err)
	assert.ErrorContains(t, err, "schema objects do not match version 1")

	require.NoError(t, conn.Exec(ctx, "DROP VIEW mxraven.mail_event_hashes_body_mv"))
	err = Verify(ctx, conn, cfg.Database)
	require.Error(t, err)
	assert.ErrorContains(t, err, "schema objects do not match")
}

func TestIntegrationMigrationPreflightWaitsForLock(t *testing.T) {
	ctx := context.Background()
	dsn := newReplicatedClickHouseDSN(t)
	etcdClient := newEtcdClient(t)

	opts, err := clickhouse.ParseDSN(dsn)
	require.NoError(t, err)
	conn, err := clickhouse.Open(opts)
	require.NoError(t, err)
	defer conn.Close() //nolint:errcheck
	require.NoError(t, conn.Exec(ctx, "CREATE DATABASE locked ENGINE = Replicated('/clickhouse/databases/locked', '01', 'test-1')"))
	require.NoError(t, conn.Exec(ctx, "CREATE TABLE locked.mail_events (event_id UUID) ENGINE = MergeTree ORDER BY event_id"))

	session, err := concurrency.NewSession(etcdClient.RawClient(), concurrency.WithTTL(lockTTL), concurrency.WithContext(ctx))
	require.NoError(t, err)
	defer session.Close() //nolint:errcheck
	mutex := concurrency.NewMutex(session, lockPrefix+"locked")
	require.NoError(t, mutex.Lock(ctx))

	errCh := make(chan error, 1)
	go func() {
		errCh <- Up(ctx, dsn, config.ClickHouse{Database: "locked"}, etcdClient)
	}()

	select {
	case err := <-errCh:
		require.Failf(t, "migration returned before lock release", "error: %v", err)
	case <-time.After(500 * time.Millisecond):
	}

	require.NoError(t, mutex.Unlock(ctx))
	err = <-errCh
	require.Error(t, err)
	assert.ErrorContains(t, err, "fresh install requires an empty ledger schema")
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

func newEtcdClient(t testing.TB) *etcdstore.Client {
	t.Helper()
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "quay.io/coreos/etcd:v3.6.11",
			ExposedPorts: []string{"2379/tcp"},
			Cmd: []string{
				"/usr/local/bin/etcd",
				"--name=test",
				"--data-dir=/tmp/etcd-data",
				"--advertise-client-urls=http://127.0.0.1:2379",
				"--listen-client-urls=http://0.0.0.0:2379",
				"--initial-advertise-peer-urls=http://127.0.0.1:2380",
				"--listen-peer-urls=http://0.0.0.0:2380",
				"--initial-cluster=test=http://127.0.0.1:2380",
				"--initial-cluster-state=new",
			},
			WaitingFor: wait.ForLog("ready to serve client requests").WithStartupTimeout(30 * time.Second),
		},
		Started: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ctr.Terminate(ctx)) })
	host, err := ctr.Host(ctx)
	require.NoError(t, err)
	port, err := ctr.MappedPort(ctx, "2379/tcp")
	require.NoError(t, err)
	client, err := etcdstore.New(etcdstore.Config{
		Endpoints:   []string{fmt.Sprintf("http://%s:%s", host, port.Port())},
		DialTimeout: 10 * time.Second,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	return client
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
