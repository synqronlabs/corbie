// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package analytics

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"uuid"

	"github.com/ClickHouse/clickhouse-go/v2"
	chdriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/stretchr/testify/require"
)

// analyticsBenchmarkConn tags each query with an ID so the benchmark can read its cost back from
// the server's query log.
type analyticsBenchmarkConn struct {
	conn chdriver.Conn
	mu   sync.Mutex
	ids  []string
}

func (c *analyticsBenchmarkConn) Query(ctx context.Context, query string, args ...any) (chdriver.Rows, error) {
	queryID := uuid.New().String()
	c.record(queryID)
	return c.conn.Query(clickhouse.Context(ctx, clickhouse.WithQueryID(queryID)), query, args...)
}

func (c *analyticsBenchmarkConn) QueryRow(ctx context.Context, query string, args ...any) chdriver.Row {
	queryID := uuid.New().String()
	c.record(queryID)
	return c.conn.QueryRow(clickhouse.Context(ctx, clickhouse.WithQueryID(queryID)), query, args...)
}

func (c *analyticsBenchmarkConn) Ping(ctx context.Context) error { return c.conn.Ping(ctx) }
func (c *analyticsBenchmarkConn) Close() error                   { return nil }

func (c *analyticsBenchmarkConn) record(queryID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ids = append(c.ids, queryID)
}

func (c *analyticsBenchmarkConn) mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.ids)
}

func (c *analyticsBenchmarkConn) since(mark int) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.ids[mark:]...)
}

type analyticsBenchmarkQueryLog struct {
	DurationMS uint64
	ReadRows   uint64
	ReadBytes  uint64
	PeakMemory uint64
	Failures   uint64
}

func TestIntegrationAnalyticsSyntheticBenchmark(t *testing.T) {
	if os.Getenv("CORBIE_RUN_ANALYTICS_BENCHMARK") != "1" {
		t.Skip("set CORBIE_RUN_ANALYTICS_BENCHMARK=1 to run the synthetic analytics benchmark")
	}
	ctx := context.Background()
	dsn := startAnalyticsClickHouse(t)
	conn := openAnalyticsClickHouse(t, dsn)

	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(31 * 24 * time.Hour)
	lifecycleStart := end.Add(-7 * 24 * time.Hour)
	scales := []struct {
		name  string
		tasks uint64
	}{
		{name: "low", tasks: 10_000},
		{name: "medium", tasks: 100_000},
	}
	for _, scale := range scales {
		tenantID := uuid.New()
		seedAnalyticsBenchmark(t, ctx, conn, tenantID, start, scale.tasks)
		traced := &analyticsBenchmarkConn{conn: conn}
		store := &Store{conn: traced, database: "default"}
		operations := []struct {
			name string
			run  func(context.Context) error
		}{
			{name: "overview", run: func(ctx context.Context) error {
				_, err := store.TimeSeries(ctx, tenantID, Window{Start: start, End: end}, GranularityDay)
				return err
			}},
			{name: "listener_breakdown", run: func(ctx context.Context) error {
				_, err := store.ListenerBreakdown(ctx, tenantID, Window{Start: start, End: end}, 10)
				return err
			}},
			{name: "domain_breakdown", run: func(ctx context.Context) error {
				_, err := store.Breakdown(ctx, tenantID, MetricQuery{Window: Window{Start: start, End: end}, Metric: "egress_tasks", Dimension: "recipient_domain", Limit: 10})
				return err
			}},
			{name: "activity_heatmap", run: func(ctx context.Context) error {
				_, err := store.ActivityHeatmap(ctx, tenantID, Window{Start: start, End: end})
				return err
			}},
			{name: "task_size_statistics", run: func(ctx context.Context) error {
				_, err := store.TaskSizeStatistics(ctx, tenantID, Window{Start: start, End: end}, GranularityDay)
				return err
			}},
			{name: "lifecycle", run: func(ctx context.Context) error {
				_, err := store.Lifecycle(ctx, tenantID, Window{Start: lifecycleStart, End: end}, end, GranularityDay)
				return err
			}},
			{name: "domain_lifecycle", run: func(ctx context.Context) error {
				_, err := store.DomainLifecycle(ctx, tenantID, DomainQuery{Window: Window{Start: lifecycleStart, End: end}, ObservationEnd: end, Limit: 10})
				return err
			}},
		}
		for _, operation := range operations {
			mark := traced.mark()
			queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			started := time.Now()
			err := operation.run(queryCtx)
			wall := time.Since(started)
			cancel()
			queryIDs := traced.since(mark)
			metrics := readAnalyticsBenchmarkQueryLog(t, ctx, conn, queryIDs)
			canceled := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
			t.Logf("scale=%s tasks=%d operation=%s wall_ms=%d server_ms=%d queries=%d read_rows=%d read_bytes=%d peak_memory_bytes=%d failures=%d canceled=%t error=%v",
				scale.name, scale.tasks, operation.name, wall.Milliseconds(), metrics.DurationMS, len(queryIDs), metrics.ReadRows, metrics.ReadBytes, metrics.PeakMemory, metrics.Failures, canceled, err)
			require.NoError(t, err)
			require.Zero(t, metrics.Failures)
		}
	}
}

func seedAnalyticsBenchmark(t *testing.T, ctx context.Context, conn chdriver.Conn, tenantID uuid.UUID, start time.Time, tasks uint64) {
	t.Helper()
	query := `INSERT INTO mail_events
    (event_id, occurred_at, task_originated_at, schema_version, event_type, source_service, tenant_id, listener_id, direction, stream_type, delivery_channel, task_class, message_ref, task_id, sender_domain, recipient_domain, rendered_eml_sha256, size_bytes, usage_metric, usage_units, smtp_status_code, enhanced_status_code, attempt, status_code)
WITH toUUID(?) AS benchmark_tenant, toDateTime64(?, 3, 'UTC') AS benchmark_start, toUInt64(?) AS benchmark_tasks
SELECT
    reinterpretAsUUID(MD5(concat(toString(benchmark_tenant), ':event:', toString(number), ':', event_type))),
    origin_at + toIntervalSecond(multiIf(event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED', 0, event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_ATTEMPTED', 1, 60 + number % 3600)),
    origin_at, 2, event_type, if(event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED', 'smtp-submission', 'smtp-egress'), benchmark_tenant,
    reinterpretAsUUID(MD5(concat('listener:', toString(number % 20)))), if(number % 2 = 0, 'MAIL_DIRECTION_OUTBOUND', 'MAIL_DIRECTION_INBOUND'),
    multiIf(number % 10 = 0, 'MAIL_STREAM_MARKETING', number % 7 = 0, 'MAIL_STREAM_SYSTEM', 'MAIL_STREAM_TRANSACTIONAL'), 'MAIL_DELIVERY_CHANNEL_SMTP',
    'MAIL_TASK_CLASS_CUSTOMER_ACTION',
    concat('message:', toString(intDiv(number, 2))), reinterpretAsUUID(MD5(concat(toString(benchmark_tenant), ':task:', toString(number)))),
    concat('sender', toString(number % 20), '.example'), concat('domain', toString(number % 100), '.example'), unhex(repeat('ab', 32)),
    1024 + number % 1048576, 'egress_task', if(event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED', 1, 0),
    multiIf(event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED', 550, event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED', 451, event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED', 250, 0),
    multiIf(event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED', '5.1.1', event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED', '4.4.7', ''),
    if(event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED', 0, if(number % 10 = 0, 2, 1)), 0
FROM (
    SELECT number, benchmark_start + toIntervalSecond(intDiv(number * 2678400, benchmark_tasks)) AS origin_at
    FROM numbers(benchmark_tasks)
)
ARRAY JOIN ['MAIL_EVENT_TYPE_EGRESS_TASK_CREATED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_ATTEMPTED', multiIf(number % 50 = 0, 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED', number % 20 = 0, 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED', number % 25 = 0, 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED')] AS event_type`
	require.NoError(t, conn.Exec(ctx, query, tenantID.String(), start, tasks))
}

func readAnalyticsBenchmarkQueryLog(t *testing.T, ctx context.Context, conn chdriver.Conn, queryIDs []string) analyticsBenchmarkQueryLog {
	t.Helper()
	if len(queryIDs) == 0 {
		return analyticsBenchmarkQueryLog{}
	}
	require.NoError(t, conn.Exec(ctx, "SYSTEM FLUSH LOGS"))
	var result analyticsBenchmarkQueryLog
	err := conn.QueryRow(ctx, `SELECT
    sum(query_duration_ms), sum(read_rows), sum(read_bytes), max(memory_usage),
    countIf(type IN ('ExceptionBeforeStart', 'ExceptionWhileProcessing'))
FROM system.query_log
WHERE has(?, query_id) AND type IN ('QueryFinish', 'ExceptionBeforeStart', 'ExceptionWhileProcessing')`, queryIDs).Scan(&result.DurationMS, &result.ReadRows, &result.ReadBytes, &result.PeakMemory, &result.Failures)
	require.NoError(t, err)
	return result
}
