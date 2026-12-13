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

// ListenerTasks is one listener's created egress task count.
type ListenerTasks struct {
	ListenerID uuid.UUID
	Tasks      int64
}

// ListenerRanking is the top listeners by task volume and the tenant's complete total.
type ListenerRanking struct {
	Items      []ListenerTasks
	TotalTasks int64
}

// TimeSeries returns the fixed overview metrics grouped into UTC calendar buckets.
func (s *Store) TimeSeries(ctx context.Context, tenantID uuid.UUID, window Window, granularity Granularity) ([]TimeBucket, error) {
	if err := s.validateQuery(tenantID, window.Start, window.End); err != nil {
		return nil, err
	}
	query, err := timeSeriesSQL(s.database, granularity)
	if err != nil {
		return nil, err
	}
	var buckets []TimeBucket
	err = s.queryRows(ctx, "tenant mail analytics time series", query,
		[]any{tenantID, window.Start.UTC(), window.End.UTC()},
		func(rows chdriver.Rows) error {
			var scanErr error
			buckets, scanErr = readBuckets(rows, "time-series")
			return scanErr
		})
	if err != nil {
		return nil, err
	}
	return buckets, nil
}

// ListenerOverview returns the fixed overview metrics for one listener, grouped into UTC calendar
// buckets. Only the requested listener's facts are aggregated, inside the tenant boundary.
func (s *Store) ListenerOverview(ctx context.Context, tenantID, listenerID uuid.UUID, window Window, granularity Granularity) ([]TimeBucket, error) {
	if err := s.validateQuery(tenantID, window.Start, window.End); err != nil {
		return nil, err
	}
	if listenerID == uuid.Nil() {
		return nil, fmt.Errorf("listener_id is required")
	}
	query, err := listenerOverviewSQL(s.database, granularity)
	if err != nil {
		return nil, err
	}
	var buckets []TimeBucket
	err = s.queryRows(ctx, "tenant mail analytics listener overview", query,
		[]any{tenantID, window.Start.UTC(), window.End.UTC(), listenerID},
		func(rows chdriver.Rows) error {
			var scanErr error
			buckets, scanErr = readBuckets(rows, "listener-overview")
			return scanErr
		})
	if err != nil {
		return nil, err
	}
	return buckets, nil
}

// ListenerBreakdown returns the top listeners by created task volume and the tenant's complete
// total. A limit outside 1..20 is refused.
func (s *Store) ListenerBreakdown(ctx context.Context, tenantID uuid.UUID, window Window, limit int) (ListenerRanking, error) {
	if err := s.validateQuery(tenantID, window.Start, window.End); err != nil {
		return ListenerRanking{}, err
	}
	if limit < 1 || limit > 20 {
		return ListenerRanking{}, fmt.Errorf("listener breakdown limit must be between 1 and 20")
	}
	var ranking ListenerRanking
	err := s.queryRows(ctx, "tenant mail analytics listener breakdown", listenerBreakdownSQL(s.database),
		[]any{tenantID, window.Start.UTC(), window.End.UTC(), limit},
		func(rows chdriver.Rows) error {
			for rows.Next() {
				var listenerText string
				var tasks, total uint64
				if err := rows.Scan(&listenerText, &tasks, &total); err != nil {
					return fmt.Errorf("scan tenant mail analytics listener-breakdown row: %w", err)
				}
				listenerID, err := uuid.Parse(listenerText)
				if err != nil {
					return fmt.Errorf("parse tenant mail analytics listener ID: %w", err)
				}
				taskCount, err := int64Count("listener task count", tasks)
				if err != nil {
					return err
				}
				totalCount, err := int64Count("listener total task count", total)
				if err != nil {
					return err
				}
				ranking.Items = append(ranking.Items, ListenerTasks{ListenerID: listenerID, Tasks: taskCount})
				ranking.TotalTasks = totalCount
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate tenant mail analytics listener-breakdown rows: %w", err)
			}
			return nil
		})
	if err != nil {
		return ListenerRanking{}, err
	}
	return ranking, nil
}

// readBuckets scans one time bucket per row.
func readBuckets(rows chdriver.Rows, kind string) ([]TimeBucket, error) {
	var buckets []TimeBucket
	for rows.Next() {
		var start time.Time
		var raw rawMetrics
		targets := append([]any{&start}, raw.targets()...)
		if err := rows.Scan(targets...); err != nil {
			return nil, fmt.Errorf("scan tenant mail analytics %s row: %w", kind, err)
		}
		metrics, err := raw.metrics()
		if err != nil {
			return nil, err
		}
		buckets = append(buckets, TimeBucket{Start: start.UTC(), Metrics: metrics})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tenant mail analytics %s rows: %w", kind, err)
	}
	return buckets, nil
}
