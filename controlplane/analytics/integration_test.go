// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package analytics

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"corbie.sh/config"
)

func TestIntegrationAnalyticsUsesFinalAndTenantBoundaries(t *testing.T) {
	ctx := context.Background()
	dsn := startAnalyticsClickHouse(t)
	store, err := NewStore(dsn, config.ClickHouse{Database: "default"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })

	tenantID := uuid.New()
	otherTenantID := uuid.New()
	listenerID := uuid.New()
	taskEventID := uuid.New()
	taskID := uuid.New()
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	conn := openAnalyticsClickHouse(t, dsn)

	insert := `INSERT INTO mail_events
    (event_id, occurred_at, schema_version, event_type, source_service, tenant_id, listener_id, delivery_channel, task_id, size_bytes, usage_units, smtp_status_code)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	require.NoError(t, conn.Exec(ctx, insert, taskEventID, start, uint32(1), "MAIL_EVENT_TYPE_EGRESS_TASK_CREATED", "smtp-submission", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", taskID, uint64(100), uint64(1), uint16(0)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start, uint32(1), "MAIL_EVENT_TYPE_MESSAGE_SUBMISSION_ACCEPTED", "smtp-submission", tenantID, listenerID, "", uuid.Nil(), uint64(0), uint64(0), uint16(0)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start, uint32(1), "MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED", "smtp-mta", tenantID, listenerID, "", uuid.Nil(), uint64(0), uint64(0), uint16(0)))
	// The replacing engine keeps the highest schema version: 200 bytes, not 100.
	require.NoError(t, conn.Exec(ctx, insert, taskEventID, start, uint32(2), "MAIL_EVENT_TYPE_EGRESS_TASK_CREATED", "smtp-submission", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", taskID, uint64(200), uint64(1), uint16(0)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start.Add(time.Minute), uint32(1), "MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED", "smtp-egress", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", taskID, uint64(0), uint64(0), uint16(250)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start.Add(2*time.Minute), uint32(1), "MAIL_EVENT_TYPE_FEEDBACK_ARF_RECEIVED", "smtp-feedback", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", taskID, uint64(0), uint64(0), uint16(550)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start.Add(3*time.Minute), uint32(1), "MAIL_EVENT_TYPE_FEEDBACK_DSN_RECEIVED", "smtp-mta", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", taskID, uint64(0), uint64(0), uint16(0)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start.Add(4*time.Minute), uint32(1), "MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED", "smtp-egress", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", uuid.New(), uint64(0), uint64(0), uint16(450)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start.Add(5*time.Minute), uint32(1), "MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED", "smtp-egress", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", uuid.New(), uint64(0), uint64(0), uint16(550)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start.Add(6*time.Minute), uint32(1), "MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED", "smtp-egress", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", uuid.New(), uint64(0), uint64(0), uint16(0)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start.Add(7*time.Minute), uint32(1), "MAIL_EVENT_TYPE_SUPPRESSION_APPLIED", "smtp-feedback", tenantID, listenerID, "", uuid.Nil(), uint64(0), uint64(0), uint16(0)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start.Add(8*time.Minute), uint32(1), "MAIL_EVENT_TYPE_FEEDBACK_DSN_RECEIVED", "smtp-feedback", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", taskID, uint64(0), uint64(0), uint16(0)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start.Add(9*time.Minute), uint32(1), "MAIL_EVENT_TYPE_FEEDBACK_ONE_CLICK_UNSUBSCRIBE_RECEIVED", "smtp-feedback", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", taskID, uint64(0), uint64(0), uint16(0)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start.Add(10*time.Minute), uint32(1), "MAIL_EVENT_TYPE_FEEDBACK_TENANT_TRAINING_RECEIVED", "smtp-feedback", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", taskID, uint64(0), uint64(0), uint16(0)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start, uint32(1), "MAIL_EVENT_TYPE_EGRESS_TASK_CREATED", "smtp-submission", otherTenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", uuid.New(), uint64(500), uint64(1), uint16(0)))
	require.NoError(t, conn.Exec(ctx, insert, uuid.New(), start.Add(time.Hour), uint32(1), "MAIL_EVENT_TYPE_EGRESS_TASK_CREATED", "smtp-submission", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", uuid.New(), uint64(900), uint64(1), uint16(0)))

	window := Window{Start: start, End: start.Add(time.Hour)}
	buckets, err := store.TimeSeries(ctx, tenantID, window, GranularityHour)
	require.NoError(t, err)
	require.Len(t, buckets, 1)
	assert.EqualValues(t, 1, buckets[0].Metrics.EgressTasks)
	assert.EqualValues(t, 1, buckets[0].Metrics.AcceptedSubmission)
	assert.EqualValues(t, 1, buckets[0].Metrics.AcceptedMTA)
	assert.EqualValues(t, 200, buckets[0].Metrics.DataBytes)
	assert.EqualValues(t, 1, buckets[0].Metrics.UsageUnits)
	assert.EqualValues(t, 1, buckets[0].Metrics.Succeeded)
	assert.EqualValues(t, 1, buckets[0].Metrics.Failed)
	assert.EqualValues(t, 1, buckets[0].Metrics.Expired)
	assert.EqualValues(t, 1, buckets[0].Metrics.Suppressed)
	assert.EqualValues(t, 1, buckets[0].Metrics.SMTPSuccessful)
	assert.EqualValues(t, 1, buckets[0].Metrics.SMTPTemporary)
	assert.EqualValues(t, 1, buckets[0].Metrics.SMTPPermanent)
	assert.EqualValues(t, 1, buckets[0].Metrics.FeedbackARF)
	assert.EqualValues(t, 1, buckets[0].Metrics.FeedbackDSN)
	assert.EqualValues(t, 1, buckets[0].Metrics.FeedbackUnsubscribe)
	assert.EqualValues(t, 1, buckets[0].Metrics.FeedbackTraining)
	assert.EqualValues(t, 1, buckets[0].Metrics.SuppressionsApplied)

	listeners, err := store.ListenerBreakdown(ctx, tenantID, window, 10)
	require.NoError(t, err)
	require.Len(t, listeners.Items, 1)
	assert.Equal(t, listenerID, listeners.Items[0].ListenerID)
	assert.EqualValues(t, 1, listeners.Items[0].Tasks)
	assert.EqualValues(t, 1, listeners.TotalTasks)

	breakdown, err := store.Breakdown(ctx, tenantID, MetricQuery{Window: window, Metric: "egress_tasks", Dimension: "listener", Limit: 10})
	require.NoError(t, err)
	require.Len(t, breakdown.Items, 1)
	assert.Equal(t, listenerID.String(), breakdown.Items[0].Key)
	assert.EqualValues(t, 1, breakdown.Total)

	heatmap, err := store.ActivityHeatmap(ctx, tenantID, window)
	require.NoError(t, err)
	require.Len(t, heatmap, 1)
	assert.Equal(t, 2, heatmap[0].ISOWeekday)
	assert.Equal(t, 0, heatmap[0].Hour)
	assert.EqualValues(t, 1, heatmap[0].Tasks)

	series, err := store.Series(ctx, tenantID, MetricQuery{
		Window: window, Metric: "egress_tasks", Dimension: "listener", Limit: 10, Granularity: GranularityHour,
	})
	require.NoError(t, err)
	require.Len(t, series, 1)
	assert.Equal(t, listenerID.String(), series[0].Key)
	assert.EqualValues(t, 1, series[0].Value)

	listenerBuckets, err := store.ListenerOverview(ctx, tenantID, listenerID, window, GranularityHour)
	require.NoError(t, err)
	require.Len(t, listenerBuckets, 1)
	assert.EqualValues(t, 1, listenerBuckets[0].Metrics.EgressTasks)
	assert.EqualValues(t, 1, listenerBuckets[0].Metrics.AcceptedSubmission)
	assert.EqualValues(t, 1, listenerBuckets[0].Metrics.AcceptedMTA)
	assert.EqualValues(t, 1, listenerBuckets[0].Metrics.Succeeded)
	otherListener, err := store.ListenerOverview(ctx, tenantID, uuid.New(), window, GranularityHour)
	require.NoError(t, err)
	assert.Empty(t, otherListener)

	lifecycleInsert := `INSERT INTO mail_events
	(event_id, occurred_at, task_originated_at, schema_version, event_type, source_service, tenant_id, listener_id, delivery_channel, task_id, size_bytes, usage_units, attempt, message_ref, rendered_eml_sha256, recipient_domain)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	lifecycleTaskID := uuid.New()
	lifecycleMessageRef := uuid.New().String()
	renderedHash := strings.Repeat("a", 32)
	require.NoError(t, conn.Exec(ctx, lifecycleInsert, uuid.New(), start.Add(10*time.Minute), start.Add(10*time.Minute), uint32(2), "MAIL_EVENT_TYPE_EGRESS_TASK_CREATED", "smtp-submission", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", lifecycleTaskID, uint64(2048), uint64(1), uint64(0), lifecycleMessageRef, renderedHash, "example.com"))
	require.NoError(t, conn.Exec(ctx, lifecycleInsert, uuid.New(), start.Add(11*time.Minute), start.Add(10*time.Minute), uint32(2), "MAIL_EVENT_TYPE_EGRESS_DELIVERY_ATTEMPTED", "smtp-egress", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", lifecycleTaskID, uint64(2048), uint64(0), uint64(1), lifecycleMessageRef, renderedHash, "example.com"))
	require.NoError(t, conn.Exec(ctx, lifecycleInsert, uuid.New(), start.Add(15*time.Minute), start.Add(10*time.Minute), uint32(2), "MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED", "smtp-egress", tenantID, listenerID, "MAIL_DELIVERY_CHANNEL_SMTP", lifecycleTaskID, uint64(2048), uint64(0), uint64(2), lifecycleMessageRef, renderedHash, "example.com"))

	lifecycle, err := store.Lifecycle(ctx, tenantID, window, start.Add(time.Hour), GranularityHour)
	require.NoError(t, err)
	assert.EqualValues(t, 1, lifecycle.CreatedTasks)
	assert.EqualValues(t, 1, lifecycle.AttemptedTasks)
	assert.EqualValues(t, 1, lifecycle.TerminalTasks)
	assert.EqualValues(t, 1, lifecycle.MultiAttemptTasks)
	assert.EqualValues(t, 1, lifecycle.LogicalMessageCount)
	assert.EqualValues(t, 1, lifecycle.UniqueRenderedContent)
	assert.EqualValues(t, 60000, lifecycle.FirstAttempt.Statistic.P50)
	assert.EqualValues(t, 300000, lifecycle.Successful.Statistic.P50)
	require.Len(t, lifecycle.TimeSeries, 1)
	require.Len(t, lifecycle.TerminalByOutcome, 1)
	assert.Equal(t, "succeeded", lifecycle.TerminalByOutcome[0].Outcome)

	domains, err := store.DomainLifecycle(ctx, tenantID, DomainQuery{
		Window: window, ObservationEnd: start.Add(time.Hour), RecipientDomain: "example.com", Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, domains.Items, 1)
	assert.Equal(t, "example.com", domains.Items[0].RecipientDomain)
	assert.EqualValues(t, 1, domains.Items[0].Succeeded)
	assert.EqualValues(t, 300000, domains.Items[0].SuccessfulLatency.P50)

	sizes, err := store.TaskSizeStatistics(ctx, tenantID, window, GranularityHour)
	require.NoError(t, err)
	require.NotEmpty(t, sizes)
}

func startAnalyticsClickHouse(t testing.TB) string {
	t.Helper()
	ctx := context.Background()
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "clickhouse/clickhouse-server:26.3-alpine",
			ExposedPorts: []string{"9000/tcp", "8123/tcp"},
			Env: map[string]string{
				"CLICKHOUSE_USER": "dev", "CLICKHOUSE_PASSWORD": "dev",
			},
			WaitingFor: wait.ForHTTP("/ping").WithPort("8123/tcp").WithStartupTimeout(60 * time.Second),
		},
		Started: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, container.Terminate(ctx)) })
	host, err := container.Host(ctx)
	require.NoError(t, err)
	port, err := container.MappedPort(ctx, "9000/tcp")
	require.NoError(t, err)
	dsn := fmt.Sprintf("clickhouse://dev:dev@%s:%s", host, port.Port())
	opts, err := clickhouse.ParseDSN(dsn)
	require.NoError(t, err)
	conn, err := clickhouse.Open(opts)
	require.NoError(t, err)
	require.NoError(t, conn.Exec(ctx, `CREATE TABLE mail_events
(
    event_id UUID,
    occurred_at DateTime64(3, 'UTC'),
    task_originated_at Nullable(DateTime64(3, 'UTC')),
    schema_version UInt32,
    event_type String,
    source_service String,
    tenant_id UUID,
    listener_id UUID,
    direction String DEFAULT '',
    stream_type String DEFAULT '',
    delivery_channel String,
    task_class String DEFAULT 'MAIL_TASK_CLASS_CUSTOMER_ACTION',
    task_id UUID,
    size_bytes UInt64,
    usage_metric String DEFAULT '',
    usage_units UInt64 DEFAULT 0,
    smtp_status_code UInt16,
    enhanced_status_code String DEFAULT '',
    status_code UInt32 DEFAULT 0,
    sender_domain String DEFAULT '',
    recipient_domain String DEFAULT '',
    feedback_signal_type String DEFAULT '',
    suppression_reason String DEFAULT '',
    suppression_scope String DEFAULT '',
    suppression_feedback_count UInt64 DEFAULT 0,
    attempt UInt64 DEFAULT 0,
    message_ref String DEFAULT '',
    rendered_eml_sha256 String DEFAULT ''
)
ENGINE = ReplacingMergeTree(schema_version)
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, event_id)`))
	require.NoError(t, conn.Close())
	return dsn
}

func openAnalyticsClickHouse(t testing.TB, dsn string) clickhouse.Conn {
	t.Helper()
	opts, err := clickhouse.ParseDSN(dsn)
	require.NoError(t, err)
	conn, err := clickhouse.Open(opts)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	return conn
}
