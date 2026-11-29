//go:build integration

package ledgerwriter

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"google.golang.org/protobuf/proto"

	ledger "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	etcdstore "corbie.sh/dns/etcd"
	clickhousemigrations "corbie.sh/store/clickhouse/migrations"
	"corbie.sh/testutil"
)

func TestIntegrationLedgerWriterPersistsMailEvent(t *testing.T) {
	ctx := context.Background()
	nc := testutil.NewNATSClient(t)
	clickhouseDSN := newClickHouseDSN(t)
	chCfg := config.ClickHouse{Database: "mxraven"}
	writer, err := NewClickHouseWriter(clickhouseDSN, chCfg)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, writer.Close())
	})

	cfg := config.LedgerWriter{
		NodeID:               "test-ledger-writer",
		StreamName:           messaging.MailLedgerStreamName,
		Subject:              messaging.MailLedgerSubject,
		SubjectWildcard:      messaging.MailLedgerSubjectWildcard,
		ConsumerName:         "test-ledger-writer-" + uuid.NewString(),
		BatchSize:            10,
		FlushIntervalMS:      100,
		AckWaitSeconds:       5,
		MaxPending:           100,
		InsertTimeoutSeconds: 5,
	}
	service, err := New(Options{
		Config:    cfg,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Messaging: nc,
		Writer:    writer,
	})
	require.NoError(t, err)

	runCtx, cancel := context.WithCancel(ctx)
	errCh := make(chan error, 1)
	go func() {
		errCh <- service.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-errCh:
		case <-time.After(5 * time.Second):
			t.Error("ledger writer did not stop")
		}
	})

	eventID := uuid.New()
	tenantID := uuid.New()
	listenerID := uuid.New()
	hash := bytesOf(0x42)
	event := &ledger.MailEvent{
		EventId:           eventID.String(),
		OccurredAtUnixMs:  time.Now().UTC().UnixMilli(),
		SchemaVersion:     schemaVersion,
		EventType:         ledger.MailEventType_MAIL_EVENT_TYPE_MESSAGE_SUBMISSION_ACCEPTED,
		SourceService:     "smtp-submission",
		TenantId:          tenantID.String(),
		ListenerId:        listenerID.String(),
		Direction:         ledger.MailDirection_MAIL_DIRECTION_OUTBOUND,
		StreamType:        ledger.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
		AcceptedEmlSha256: hash,
	}
	require.Eventually(t, func() bool {
		return nc.Publish(ctx, cfg.Subject, event, messaging.WithMessageID(event.GetEventId())) == nil
	}, 5*time.Second, 100*time.Millisecond)

	queryConn, err := openClickHouse(clickhouseDSN)
	require.NoError(t, err)
	defer queryConn.Close() //nolint:errcheck

	require.Eventually(t, func() bool {
		select {
		case err := <-errCh:
			t.Fatalf("ledger writer exited before persisting event: %v", err)
		default:
		}
		var count uint64
		err := queryConn.QueryRow(ctx, "SELECT count() FROM `mxraven`.`mail_events` WHERE event_id = ?", eventID).Scan(&count)
		return err == nil && count == 1
	}, 10*time.Second, 200*time.Millisecond)
	require.Eventually(t, func() bool {
		var count uint64
		err := queryConn.QueryRow(ctx, "SELECT count() FROM `mxraven`.`mail_event_hashes` WHERE event_id = ? AND hash_kind = 'accepted_eml_sha256' AND listener_id = ? AND direction = ? AND stream_type = ?", eventID, listenerID, ledger.MailDirection_MAIL_DIRECTION_OUTBOUND.String(), ledger.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL.String()).Scan(&count)
		return err == nil && count == 1
	}, 10*time.Second, 200*time.Millisecond)

	originatedAt := time.Now().UTC().Add(-time.Minute).UnixMilli()
	batchID := uuid.NewString()
	batchEvents := make([]*ledger.MailEvent, 0, 2)
	for range 2 {
		batchEvents = append(batchEvents, &ledger.MailEvent{
			EventId:                uuid.NewString(),
			OccurredAtUnixMs:       time.Now().UTC().UnixMilli(),
			SchemaVersion:          schemaVersion,
			EventType:              ledger.MailEventType_MAIL_EVENT_TYPE_EGRESS_TASK_CREATED,
			SourceService:          "smtp-submission",
			TenantId:               tenantID.String(),
			ListenerId:             listenerID.String(),
			Direction:              ledger.MailDirection_MAIL_DIRECTION_OUTBOUND,
			StreamType:             ledger.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
			DeliveryChannel:        ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
			TaskId:                 uuid.NewString(),
			TaskOriginatedAtUnixMs: &originatedAt,
			TaskClass:              ledger.MailTaskClass_MAIL_TASK_CLASS_CUSTOMER_ACTION,
		})
	}
	batch := &ledger.MailEventBatch{BatchId: batchID, Events: batchEvents}
	require.NoError(t, nc.Publish(ctx, messaging.MailLedgerBatchSubject, batch, messaging.WithMessageID(batchID)))
	require.Eventually(t, func() bool {
		var count uint64
		err := queryConn.QueryRow(ctx, `SELECT count()
FROM mxraven.mail_events
WHERE event_id IN (?, ?)
  AND task_originated_at IS NOT NULL
  AND task_class = ?`,
			uuid.MustParse(batchEvents[0].GetEventId()),
			uuid.MustParse(batchEvents[1].GetEventId()),
			ledger.MailTaskClass_MAIL_TASK_CLASS_CUSTOMER_ACTION.String(),
		).Scan(&count)
		return err == nil && count == 2
	}, 10*time.Second, 200*time.Millisecond)

	require.NoError(t, nc.JetStream().DeleteConsumer(ctx, cfg.StreamName, cfg.ConsumerName))
	recoveredEvent := proto.Clone(event).(*ledger.MailEvent)
	recoveredEvent.EventId = uuid.NewString()
	recoveredEvent.OccurredAtUnixMs = time.Now().UTC().UnixMilli()
	require.NoError(t, nc.Publish(ctx, cfg.Subject, recoveredEvent, messaging.WithMessageID(recoveredEvent.GetEventId())))
	require.Eventually(t, func() bool {
		select {
		case err := <-errCh:
			t.Fatalf("ledger writer exited before recovering consumer: %v", err)
		default:
		}
		var count uint64
		err := queryConn.QueryRow(ctx, "SELECT count() FROM `mxraven`.`mail_events` WHERE event_id = ?", uuid.MustParse(recoveredEvent.GetEventId())).Scan(&count)
		return err == nil && count == 1 && service.ConsumerHealth(ctx) == nil
	}, 15*time.Second, 200*time.Millisecond)
	// Consumer recovery replays the stream, but the writer's deterministic insert
	// deduplication token collapses a replayed batch that matches the original
	// insert, so a replay does not always add a raw row. Assert the invariant the
	// ledger depends on instead: any replay resolves to one logical event.
	require.Eventually(t, func() bool {
		var count uint64
		err := queryConn.QueryRow(ctx, "SELECT count() FROM `mxraven`.`mail_events` FINAL WHERE event_id = ?", eventID).Scan(&count)
		return err == nil && count == 1
	}, 10*time.Second, 200*time.Millisecond)

	duplicate, err := mapMailEvent(event)
	require.NoError(t, err)
	otherEvent := proto.Clone(event).(*ledger.MailEvent)
	otherEvent.EventId = uuid.NewString()
	other, err := mapMailEvent(otherEvent)
	require.NoError(t, err)
	require.NoError(t, writer.InsertMailEvents(ctx, []mailEventRow{duplicate, other}))

	var rawCount, finalCount uint64
	require.NoError(t, queryConn.QueryRow(ctx, "SELECT count() FROM `mxraven`.`mail_events` WHERE event_id = ?", eventID).Scan(&rawCount))
	require.NoError(t, queryConn.QueryRow(ctx, "SELECT count() FROM `mxraven`.`mail_events` FINAL WHERE event_id = ?", eventID).Scan(&finalCount))
	// The explicit insert is deliberately re-composed, so its deduplication token
	// differs and it adds a raw at-least-once row; FINAL collapses it to one.
	assert.GreaterOrEqual(t, rawCount, uint64(2))
	assert.Equal(t, uint64(1), finalCount)
}

func newClickHouseDSN(t testing.TB) string {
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
				Reader:            strings.NewReader(integrationClickHouseKeeperConfig),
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
	t.Cleanup(func() {
		require.NoError(t, ctr.Terminate(ctx))
	})
	host, err := ctr.Host(ctx)
	require.NoError(t, err)
	port, err := ctr.MappedPort(ctx, "9000/tcp")
	require.NoError(t, err)
	dsn := fmt.Sprintf("clickhouse://dev:dev@%s:%s", host, port.Port())
	conn, err := openClickHouse(dsn)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return conn.Exec(ctx, "CREATE DATABASE mxraven ENGINE = Replicated('/clickhouse/databases/mxraven', '01', 'test-1')") == nil
	}, 30*time.Second, 500*time.Millisecond)
	require.NoError(t, conn.Close())
	etcdClient := newLedgerTestEtcdClient(t)
	require.NoError(t, clickhousemigrations.Up(ctx, dsn, config.ClickHouse{Database: "mxraven"}, etcdClient))
	return dsn
}

func openClickHouse(dsn string) (clickhouse.Conn, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	return clickhouse.Open(opts)
}

func newLedgerTestEtcdClient(t testing.TB) *etcdstore.Client {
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

const integrationClickHouseKeeperConfig = `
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
      <server><id>1</id><hostname>localhost</hostname><port>9234</port></server>
    </raft_configuration>
  </keeper_server>
  <zookeeper>
    <node><host>localhost</host><port>9181</port></node>
  </zookeeper>
  <macros><shard>01</shard><replica>test-1</replica></macros>
  <default_replica_path>/clickhouse/tables/{shard}/{database}/{table}</default_replica_path>
  <default_replica_name>{replica}</default_replica_name>
</clickhouse>`
