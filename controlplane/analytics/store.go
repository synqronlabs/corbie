// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"fmt"
	"strings"
	"time"

	"uuid"

	chdriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"corbie.sh/config"
	chconn "corbie.sh/store/clickhouse"
	clickhousemigrations "corbie.sh/store/clickhouse/migrations"
)

// TimeBucket is one observed bucket of a metric time series. The query returns only non-empty
// buckets; the service zero-fills the interval.
type TimeBucket struct {
	Start   time.Time
	Metrics Metrics
}

// connection is the narrow slice of *chdriver.Conn the analytics store uses.
type connection interface {
	Query(ctx context.Context, query string, args ...any) (chdriver.Rows, error)
	QueryRow(ctx context.Context, query string, args ...any) chdriver.Row
	Ping(ctx context.Context) error
	Close() error
}

// Store reads tenant-scoped mail analytics from the ClickHouse mail ledger. It is the Queryer a
// Service runs its operations against.
type Store struct {
	conn     connection
	database string
}

// NewStore opens the read-only ClickHouse analytics connection. The caller owns Close.
func NewStore(dsn string, cfg config.ClickHouse) (*Store, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, fmt.Errorf("clickhouse analytics dsn is empty")
	}
	resolved, err := config.ResolveClickHouse(cfg)
	if err != nil {
		return nil, fmt.Errorf("resolve clickhouse analytics config: %w", err)
	}
	conn, err := chconn.Open(dsn, cfg.TLSCAFile)
	if err != nil {
		return nil, fmt.Errorf("clickhouse analytics: %w", err)
	}
	return &Store{conn: conn, database: resolved.Database}, nil
}

// Close releases the ClickHouse connection. A nil store is a no-op.
func (s *Store) Close() error {
	if s == nil || s.conn == nil {
		return nil
	}
	if err := s.conn.Close(); err != nil {
		return fmt.Errorf("close clickhouse analytics connection: %w", err)
	}
	return nil
}

// Ping checks ClickHouse connectivity for readiness reporting.
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("clickhouse analytics is not configured")
	}
	if err := s.conn.Ping(ctx); err != nil {
		return fmt.Errorf("ping clickhouse analytics: %w", err)
	}
	return nil
}

// VerifySchema checks that the mail ledger schema this build requires exists.
func (s *Store) VerifySchema(ctx context.Context) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("clickhouse analytics is not configured")
	}
	if err := clickhousemigrations.Verify(ctx, s.conn, s.database); err != nil {
		return fmt.Errorf("verify clickhouse analytics schema: %w", err)
	}
	return nil
}

// validateQuery refuses a query with no tenant or an invalid window before it reaches ClickHouse, so
// no analytics query can aggregate across workspaces or read an unbounded interval.
func (s *Store) validateQuery(tenantID uuid.UUID, start, end time.Time) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("clickhouse analytics is not configured")
	}
	if tenantID == uuid.Nil() {
		return fmt.Errorf("tenant_id is required")
	}
	if start.IsZero() || end.IsZero() || !start.Before(end) {
		return fmt.Errorf("analytics interval must have a start before its end")
	}
	return nil
}

// queryRows runs one query, hands its rows to scan, and closes them. A close failure is reported
// only when the scan itself succeeded.
func (s *Store) queryRows(ctx context.Context, what, query string, args []any, scan func(chdriver.Rows) error) (err error) {
	rows, err := s.conn.Query(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("query %s: %w", what, err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close %s rows: %w", what, closeErr)
		}
	}()
	return scan(rows)
}
