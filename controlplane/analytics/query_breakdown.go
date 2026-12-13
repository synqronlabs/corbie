// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"fmt"
	"time"

	"uuid"

	chdriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// BreakdownValue is one ranked dimension value.
type BreakdownValue struct {
	Key   string
	Value int64
}

// BreakdownResult is a ranking and the tenant's complete total for the metric.
type BreakdownResult struct {
	Items []BreakdownValue
	Total int64
}

// MetricQuery is one tenant-scoped metric query over a validated window.
type MetricQuery struct {
	Window      Window
	Metric      string
	Dimension   string
	Limit       int
	Granularity Granularity
}

// SeriesValue is one observed value for a dimension key in a UTC bucket.
type SeriesValue struct {
	Start time.Time
	Key   string
	Value int64
}

// Breakdown aggregates one allow-listed metric by one compatible dimension. A limit outside 1..20
// and an unsupported pair are refused.
func (s *Store) Breakdown(ctx context.Context, tenantID uuid.UUID, q MetricQuery) (BreakdownResult, error) {
	if err := s.validateQuery(tenantID, q.Window.Start, q.Window.End); err != nil {
		return BreakdownResult{}, err
	}
	if q.Limit < 1 || q.Limit > 20 {
		return BreakdownResult{}, fmt.Errorf("analytics breakdown limit must be between 1 and 20")
	}
	query, err := breakdownSQL(s.database, q.Metric, q.Dimension)
	if err != nil {
		return BreakdownResult{}, err
	}
	var result BreakdownResult
	err = s.queryRows(ctx, "tenant mail analytics breakdown", query,
		[]any{tenantID, q.Window.Start.UTC(), q.Window.End.UTC(), q.Limit},
		func(rows chdriver.Rows) error {
			for rows.Next() {
				var key string
				var value, total uint64
				if err := rows.Scan(&key, &value, &total); err != nil {
					return fmt.Errorf("scan tenant mail analytics breakdown row: %w", err)
				}
				converted, err := int64Count("breakdown value", value)
				if err != nil {
					return err
				}
				totalConverted, err := int64Count("breakdown total", total)
				if err != nil {
					return err
				}
				result.Items = append(result.Items, BreakdownValue{Key: key, Value: converted})
				result.Total = totalConverted
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate tenant mail analytics breakdown: %w", err)
			}
			return nil
		})
	if err != nil {
		return BreakdownResult{}, err
	}
	return result, nil
}

// Series returns sparse, bounded additive metric series: the dimension's top values over the whole
// interval, with the remainder grouped into "other".
func (s *Store) Series(ctx context.Context, tenantID uuid.UUID, q MetricQuery) ([]SeriesValue, error) {
	if err := s.validateQuery(tenantID, q.Window.Start, q.Window.End); err != nil {
		return nil, err
	}
	if q.Limit < 1 || q.Limit > 20 {
		return nil, fmt.Errorf("analytics series limit must be between 1 and 20")
	}
	query, err := seriesSQL(s.database, q.Granularity, q.Metric, q.Dimension)
	if err != nil {
		return nil, err
	}
	var values []SeriesValue
	err = s.queryRows(ctx, "tenant mail analytics series", query,
		[]any{tenantID, q.Window.Start.UTC(), q.Window.End.UTC(), q.Limit},
		func(rows chdriver.Rows) error {
			for rows.Next() {
				var value SeriesValue
				var raw uint64
				if err := rows.Scan(&value.Start, &value.Key, &raw); err != nil {
					return fmt.Errorf("scan tenant mail analytics series row: %w", err)
				}
				value.Start = value.Start.UTC()
				converted, err := int64Count("analytics series value", raw)
				if err != nil {
					return err
				}
				value.Value = converted
				values = append(values, value)
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate tenant mail analytics series: %w", err)
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return values, nil
}
