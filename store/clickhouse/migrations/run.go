// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	chdriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"corbie.sh/config"
	chconn "corbie.sh/store/clickhouse"
)

const (
	// LatestVersion is the highest migration embedded in FS.
	LatestVersion = int64(2)

	versionTable = "goose_db_version"
)

// Up applies all pending ClickHouse migrations while holding locker, which
// serializes runs across processes.
func Up(ctx context.Context, dsn string, cfg config.ClickHouse, locker lock.Locker) error {
	if locker == nil {
		return fmt.Errorf("clickhouse migration locker is nil")
	}
	db, database, err := openDB(dsn, cfg)
	if err != nil {
		return err
	}
	defer db.Close() //nolint:errcheck

	return migrateLocked(ctx, db, database, locker)
}

func migrateLocked(ctx context.Context, db *sql.DB, database string, locker lock.Locker) error {
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping clickhouse migration database: %w", err)
	}
	if err := validateDatabase(ctx, db, database); err != nil {
		return err
	}
	store, err := newVersionTableStore()
	if err != nil {
		return err
	}
	// Create the version table before validating and before goose runs, so a
	// pre-existing table of the wrong shape fails here rather than mid-migration.
	if err := store.CreateVersionTable(ctx, db); err != nil {
		return err
	}
	queryRow := func(ctx context.Context, query string, args ...any) scanRow {
		return db.QueryRowContext(ctx, query, args...)
	}
	if err := validateVersionTable(ctx, database, queryRow); err != nil {
		return err
	}
	provider, err := goose.NewProvider(
		goose.DialectCustom,
		db,
		FS,
		goose.WithStore(store),
		goose.WithLocker(locker),
	)
	if err != nil {
		return fmt.Errorf("create clickhouse migration provider: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("apply clickhouse migrations: %w", err)
	}
	if err := verifyWithQuery(ctx, database, queryRow); err != nil {
		return fmt.Errorf("verify migrated clickhouse schema: %w", err)
	}
	return nil
}

type schemaQueryConn interface {
	QueryRow(context.Context, string, ...any) chdriver.Row
}

type scanRow interface {
	Scan(...any) error
}

type queryRowFunc func(context.Context, string, ...any) scanRow

// Verify checks that the database has the schema version required by this build.
func Verify(ctx context.Context, conn schemaQueryConn, database string) error {
	if conn == nil {
		return fmt.Errorf("clickhouse schema connection is nil")
	}
	database = normalizedDatabase(database)
	return verifyWithQuery(ctx, database, func(ctx context.Context, query string, args ...any) scanRow {
		return conn.QueryRow(ctx, query, args...)
	})
}

func verifyWithQuery(ctx context.Context, database string, queryRow queryRowFunc) error {
	var version int64
	query := fmt.Sprintf("SELECT maxIf(version_id, is_applied = 1) FROM %s.%s", quoteIdent(database), quoteIdent(versionTable))
	if err := queryRow(ctx, query).Scan(&version); err != nil {
		return fmt.Errorf("query clickhouse schema version: %w", err)
	}
	if version != LatestVersion {
		return fmt.Errorf("clickhouse schema version is %d, require %d", version, LatestVersion)
	}
	var databaseEngine string
	if err := queryRow(ctx, "SELECT engine FROM system.databases WHERE name = ?", database).Scan(&databaseEngine); err != nil {
		return fmt.Errorf("inspect clickhouse database %q: %w", database, err)
	}
	if databaseEngine != "Replicated" {
		return fmt.Errorf("clickhouse database %q uses engine %q, require Replicated", database, databaseEngine)
	}
	return validateSchema(ctx, database, queryRow)
}

func openDB(dsn string, cfg config.ClickHouse) (*sql.DB, string, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, "", fmt.Errorf("clickhouse dsn is empty")
	}
	resolved, err := config.ResolveClickHouse(cfg)
	if err != nil {
		return nil, "", err
	}
	opts, err := chconn.Options(dsn, cfg.TLSCAFile)
	if err != nil {
		return nil, "", err
	}
	opts.Auth.Database = resolved.Database
	return clickhouse.OpenDB(opts), resolved.Database, nil
}

func validateDatabase(ctx context.Context, db *sql.DB, database string) error {
	var engine string
	if err := db.QueryRowContext(ctx, "SELECT engine FROM system.databases WHERE name = ?", database).Scan(&engine); err != nil {
		return fmt.Errorf("inspect clickhouse database %q: %w", database, err)
	}
	if engine != "Replicated" {
		return fmt.Errorf("clickhouse database %q uses engine %q, require Replicated", database, engine)
	}
	return nil
}

type columnSpec struct {
	name              string
	typeName          string
	defaultKind       string
	defaultExpression string
}

// expectedColumns is the contract at LatestVersion: every column of the two tables, with the type
// and default the migrations create.
var expectedColumns = map[string][]columnSpec{
	"mail_events": {
		{name: "event_id", typeName: "UUID"},
		{name: "occurred_at", typeName: "DateTime64(3, 'UTC')"},
		{name: "task_originated_at", typeName: "Nullable(DateTime64(3, 'UTC'))"},
		{name: "event_date", typeName: "Date", defaultKind: "MATERIALIZED", defaultExpression: "toDate(occurred_at)"},
		{name: "schema_version", typeName: "UInt32"},
		{name: "event_type", typeName: "LowCardinality(String)"},
		{name: "source_service", typeName: "LowCardinality(String)"},
		{name: "tenant_id", typeName: "UUID"},
		{name: "listener_id", typeName: "UUID"},
		{name: "direction", typeName: "LowCardinality(String)"},
		{name: "stream_type", typeName: "LowCardinality(String)"},
		{name: "delivery_channel", typeName: "LowCardinality(String)"},
		{name: "task_class", typeName: "LowCardinality(String)"},
		{name: "message_ref", typeName: "String"},
		{name: "task_id", typeName: "UUID"},
		{name: "sender_domain", typeName: "LowCardinality(String)"},
		{name: "recipient_domain", typeName: "LowCardinality(String)"},
		{name: "sender_hmac_sha256", typeName: "String"},
		{name: "recipient_hmac_sha256", typeName: "String"},
		{name: "mailbox_hmac_key_id", typeName: "LowCardinality(String)"},
		{name: "accepted_eml_sha256", typeName: "String"},
		{name: "rendered_eml_sha256", typeName: "String"},
		{name: "body_sha256", typeName: "String"},
		{name: "size_bytes", typeName: "UInt64"},
		{name: "usage_metric", typeName: "LowCardinality(String)"},
		{name: "usage_units", typeName: "UInt64"},
		{name: "smtp_status_code", typeName: "UInt16"},
		{name: "enhanced_status_code", typeName: "LowCardinality(String)"},
		{name: "attempt", typeName: "UInt64"},
		{name: "status_code", typeName: "UInt32"},
		{name: "feedback_signal_type", typeName: "LowCardinality(String)"},
		{name: "suppression_scope", typeName: "LowCardinality(String)"},
		{name: "suppression_reason", typeName: "LowCardinality(String)"},
		{name: "suppression_feedback_count", typeName: "UInt64"},
		{name: "trace_id", typeName: "String"},
	},
	"mail_event_hashes": {
		{name: "tenant_id", typeName: "UUID"},
		{name: "hash_kind", typeName: "LowCardinality(String)"},
		{name: "hash", typeName: "String"},
		{name: "listener_id", typeName: "UUID"},
		{name: "direction", typeName: "LowCardinality(String)"},
		{name: "stream_type", typeName: "LowCardinality(String)"},
		{name: "occurred_at", typeName: "DateTime64(3, 'UTC')"},
		{name: "event_id", typeName: "UUID"},
		{name: "schema_version", typeName: "UInt32"},
		{name: "message_ref", typeName: "String"},
		{name: "task_id", typeName: "UUID"},
	},
}

// validateSchema checks that the database holds exactly the baseline's objects
// and columns, and nothing else.
func validateSchema(ctx context.Context, database string, queryRow queryRowFunc) error {
	tableCondition := `(name = 'mail_events'
        AND engine = 'ReplicatedReplacingMergeTree'
        AND sorting_key = 'tenant_id, event_id'
        AND partition_key = 'toYYYYMM(occurred_at)'
        AND position(engine_full, 'schema_version') > 0)
    OR (name = 'mail_event_hashes'
        AND engine = 'ReplicatedReplacingMergeTree'
        AND sorting_key = 'tenant_id, hash_kind, hash, event_id'
        AND partition_key = 'toYYYYMM(occurred_at)'
        AND position(engine_full, 'schema_version') > 0)
    OR (name = 'mail_event_hashes_accepted_mv'
        AND engine = 'MaterializedView'
        AND position(create_table_query, 'accepted_eml_sha256') > 0
        AND position(create_table_query, 'schema_version') > 0
        AND match(create_table_query, 'TO .*mail_event_hashes')
        AND match(create_table_query, 'FROM .*mail_events'))
    OR (name = 'mail_event_hashes_rendered_mv'
        AND engine = 'MaterializedView'
        AND position(create_table_query, 'rendered_eml_sha256') > 0
        AND position(create_table_query, 'schema_version') > 0
        AND match(create_table_query, 'TO .*mail_event_hashes')
        AND match(create_table_query, 'FROM .*mail_events'))
    OR (name = 'mail_event_hashes_body_mv'
        AND engine = 'MaterializedView'
        AND position(create_table_query, 'body_sha256') > 0
        AND position(create_table_query, 'schema_version') > 0
        AND match(create_table_query, 'TO .*mail_event_hashes')
        AND match(create_table_query, 'FROM .*mail_events'))`
	objectQuery := fmt.Sprintf(`SELECT count(), countIf(%s)
FROM system.tables
WHERE database = ?
  AND name IN ('mail_events', 'mail_event_hashes', 'mail_event_hashes_accepted_mv', 'mail_event_hashes_rendered_mv', 'mail_event_hashes_body_mv')`, tableCondition)
	var objectCount, matchingObjectCount uint64
	if err := queryRow(ctx, objectQuery, database).Scan(&objectCount, &matchingObjectCount); err != nil {
		return fmt.Errorf("inspect clickhouse schema objects: %w", err)
	}
	if objectCount != matchingObjectCount || objectCount != 5 {
		return fmt.Errorf("clickhouse schema objects do not match version %d", LatestVersion)
	}

	columnCondition, expectedColumnCount := expectedColumnCondition(expectedColumns)
	columnQuery := fmt.Sprintf(`SELECT
    countIf(table = 'mail_events'),
    countIf(table = 'mail_event_hashes'),
    countIf(%s)
FROM system.columns
WHERE database = ? AND table IN ('mail_events', 'mail_event_hashes')`, columnCondition)
	var eventColumnCount, hashColumnCount, matchingColumnCount uint64
	if err := queryRow(ctx, columnQuery, database).Scan(&eventColumnCount, &hashColumnCount, &matchingColumnCount); err != nil {
		return fmt.Errorf("inspect clickhouse schema columns: %w", err)
	}
	columnCount := eventColumnCount + hashColumnCount
	eventColumnsMatch := eventColumnCount == uint64(len(expectedColumns["mail_events"]))
	hashColumnsMatch := hashColumnCount == uint64(len(expectedColumns["mail_event_hashes"]))
	if !eventColumnsMatch || !hashColumnsMatch || columnCount != matchingColumnCount {
		return fmt.Errorf("clickhouse schema columns do not match version %d", LatestVersion)
	}
	if columnCount != uint64(expectedColumnCount) { // #nosec G115 -- expected column count is a small schema constant
		return fmt.Errorf("clickhouse schema columns do not match version %d", LatestVersion)
	}
	return nil
}

func expectedColumnCondition(expectedColumns map[string][]columnSpec) (string, int) {
	conditions := make([]string, 0)
	count := 0
	for table, columns := range expectedColumns {
		for _, column := range columns {
			conditions = append(conditions, fmt.Sprintf(
				"(table = %s AND name = %s AND type = %s AND default_kind = %s AND default_expression = %s)",
				quoteString(table),
				quoteString(column.name),
				quoteString(column.typeName),
				quoteString(column.defaultKind),
				quoteString(column.defaultExpression),
			))
			count++
		}
	}
	return strings.Join(conditions, " OR "), count
}

func validateVersionTable(ctx context.Context, database string, queryRow queryRowFunc) error {
	var engine, sortingKey string
	if err := queryRow(ctx,
		"SELECT engine, sorting_key FROM system.tables WHERE database = ? AND name = ?",
		database, versionTable,
	).Scan(&engine, &sortingKey); err != nil {
		return fmt.Errorf("inspect clickhouse migration history: %w", err)
	}
	if engine != "ReplicatedMergeTree" {
		return fmt.Errorf("clickhouse migration history uses engine %q, require ReplicatedMergeTree", engine)
	}
	if sortingKey != "date, tstamp, version_id" {
		return fmt.Errorf("clickhouse migration history uses sorting key %q, require %q", sortingKey, "date, tstamp, version_id")
	}

	var columnCount, matchingColumnCount uint64
	if err := queryRow(ctx, `SELECT count(), countIf(
    (name = 'version_id' AND type = 'Int64' AND default_kind = '' AND default_expression = '')
 OR (name = 'is_applied' AND type = 'UInt8' AND default_kind = '' AND default_expression = '')
 OR (name = 'date' AND type = 'Date' AND default_kind = 'DEFAULT' AND default_expression = 'now()')
 OR (name = 'tstamp' AND type = 'DateTime' AND default_kind = 'DEFAULT' AND default_expression = 'now()'))
FROM system.columns
WHERE database = ? AND table = ?`, database, versionTable).Scan(&columnCount, &matchingColumnCount); err != nil {
		return fmt.Errorf("inspect clickhouse migration history columns: %w", err)
	}
	if columnCount != 4 || matchingColumnCount != 4 {
		return fmt.Errorf("clickhouse migration history columns do not match Goose ClickHouse schema")
	}
	return nil
}

func normalizedDatabase(database string) string {
	database = strings.TrimSpace(database)
	if database == "" {
		return config.DefaultClickHouseDatabase
	}
	return database
}

func quoteIdent(value string) string {
	return "`" + strings.ReplaceAll(value, "`", "``") + "`"
}

func quoteString(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}
