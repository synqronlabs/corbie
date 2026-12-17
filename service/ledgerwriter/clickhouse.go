// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ledgerwriter

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	chdriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"corbie.sh/config"
	chconn "corbie.sh/store/clickhouse"
	clickhousemigrations "corbie.sh/store/clickhouse/migrations"
)

const (
	mailEventsTable = "mail_events"
)

type mailEventWriter interface {
	InsertMailEvents(context.Context, []mailEventRow) error
}

type clickHouseConn interface {
	Ping(context.Context) error
	PrepareBatch(context.Context, string, ...chdriver.PrepareBatchOption) (chdriver.Batch, error)
	QueryRow(context.Context, string, ...any) chdriver.Row
	Close() error
}

// ClickHouseWriter persists mail ledger events to ClickHouse with
// idempotent batched inserts. Use NewClickHouseWriter to construct; Close
// releases the connection.
type ClickHouseWriter struct {
	conn     clickHouseConn
	database string
}

// NewClickHouseWriter connects to ClickHouse for ledger event writes. The
// caller owns Close.
func NewClickHouseWriter(dsn string, cfg config.ClickHouse) (*ClickHouseWriter, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, fmt.Errorf("clickhouse dsn is empty")
	}
	resolved, err := config.ResolveClickHouse(cfg)
	if err != nil {
		return nil, err
	}
	conn, err := chconn.Open(dsn, cfg.TLSCAFile)
	if err != nil {
		return nil, err
	}
	return &ClickHouseWriter{conn: conn, database: resolved.Database}, nil
}

// Close releases the underlying ClickHouse connection. A nil writer is a no-op.
func (w *ClickHouseWriter) Close() error {
	if w == nil || w.conn == nil {
		return nil
	}
	return w.conn.Close()
}

// Ping verifies ClickHouse connectivity for readiness reporting.
func (w *ClickHouseWriter) Ping(ctx context.Context) error {
	if w == nil || w.conn == nil {
		return fmt.Errorf("clickhouse writer is nil")
	}
	if err := w.conn.Ping(ctx); err != nil {
		return fmt.Errorf("clickhouse writer ping: %w", err)
	}
	return nil
}

// VerifySchema checks that the expected ledger schema is present, failing
// fast on drift instead of at insert time.
func (w *ClickHouseWriter) VerifySchema(ctx context.Context) error {
	if w == nil || w.conn == nil {
		return fmt.Errorf("clickhouse writer is nil")
	}
	if err := clickhousemigrations.Verify(ctx, w.conn, w.database); err != nil {
		return fmt.Errorf("verify clickhouse schema: %w", err)
	}
	return nil
}

// InsertMailEvents writes one deduplicated batch of mail events. An empty
// batch is a no-op returning nil.
func (w *ClickHouseWriter) InsertMailEvents(ctx context.Context, rows []mailEventRow) error {
	if len(rows) == 0 {
		return nil
	}
	rows = slices.Clone(rows)
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].EventID.String() < rows[j].EventID.String()
	})
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"insert_deduplicate": 1,
		"deduplicate_blocks_in_dependent_materialized_views": 1,
		"insert_deduplication_token":                         batchDeduplicationToken(rows),
	}))
	batch, err := w.conn.PrepareBatch(ctx, insertMailEventsSQL(w.database))
	if err != nil {
		return fmt.Errorf("prepare mail event insert: %w", err)
	}
	defer func() {
		// Best-effort close; a successful Send already releases the batch.
		_ = batch.Close()
	}()
	for _, row := range rows {
		if err := batch.Append(
			row.EventID,
			row.OccurredAt,
			row.TaskOriginatedAt,
			row.SchemaVersion,
			row.EventType,
			row.SourceService,
			row.TenantID,
			row.ListenerID,
			row.Direction,
			row.StreamType,
			row.DeliveryChannel,
			row.TaskClass,
			row.MessageRef,
			row.TaskID,
			row.SenderDomain,
			row.RecipientDomain,
			row.SenderHMACSHA256,
			row.RecipientHMACSHA256,
			row.MailboxHMACKeyID,
			row.AcceptedEMLSHA256,
			row.RenderedEMLSHA256,
			row.BodySHA256,
			row.SizeBytes,
			row.UsageMetric,
			row.UsageUnits,
			row.SMTPStatusCode,
			row.EnhancedStatusCode,
			row.Attempt,
			row.StatusCode,
			row.FeedbackSignalType,
			row.SuppressionScope,
			row.SuppressionReason,
			row.SuppressionCount,
			row.TraceID,
		); err != nil {
			return fmt.Errorf("append mail event %s: %w", row.EventID, err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("send mail event batch: %w", err)
	}
	return nil
}

func batchDeduplicationToken(rows []mailEventRow) string {
	hash := sha256.New()
	for _, row := range rows {
		_, _ = hash.Write(row.EventID[:])
	}
	return fmt.Sprintf("corbie-mail-events-%x", hash.Sum(nil))
}

func insertMailEventsSQL(database string) string {
	return fmt.Sprintf(`INSERT INTO %s.%s (
    event_id,
    occurred_at,
    task_originated_at,
    schema_version,
    event_type,
    source_service,
    tenant_id,
    listener_id,
    direction,
    stream_type,
    delivery_channel,
    task_class,
    message_ref,
    task_id,
    sender_domain,
    recipient_domain,
    sender_hmac_sha256,
    recipient_hmac_sha256,
    mailbox_hmac_key_id,
    accepted_eml_sha256,
    rendered_eml_sha256,
    body_sha256,
    size_bytes,
    usage_metric,
    usage_units,
    smtp_status_code,
    enhanced_status_code,
    attempt,
    status_code,
    feedback_signal_type,
    suppression_scope,
    suppression_reason,
    suppression_feedback_count,
    trace_id
)`, quoteIdent(database), quoteIdent(mailEventsTable))
}

func quoteIdent(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		value = config.DefaultClickHouseDatabase
	}
	return "`" + strings.ReplaceAll(value, "`", "``") + "`"
}
