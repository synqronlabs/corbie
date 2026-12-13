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

// TaskSizeBucket contains the task-created message-size statistics for one UTC bucket.
type TaskSizeBucket struct {
	Start       time.Time
	SampleCount int64
	Average     float64
	P50         float64
	P90         float64
	P95         float64
	P99         float64
}

// TaskSizeStatistics reports the task-created size distribution per UTC bucket.
func (s *Store) TaskSizeStatistics(ctx context.Context, tenantID uuid.UUID, window Window, granularity Granularity) ([]TaskSizeBucket, error) {
	if err := s.validateQuery(tenantID, window.Start, window.End); err != nil {
		return nil, err
	}
	query, err := taskSizeStatisticsSQL(s.database, granularity)
	if err != nil {
		return nil, err
	}
	var values []TaskSizeBucket
	err = s.queryRows(ctx, "tenant mail analytics task size statistics", query,
		[]any{tenantID, window.Start.UTC(), window.End.UTC()},
		func(rows chdriver.Rows) error {
			for rows.Next() {
				var value TaskSizeBucket
				var count uint64
				var quantiles []float64
				if err := rows.Scan(&value.Start, &count, &value.Average, &quantiles); err != nil {
					return fmt.Errorf("scan tenant mail analytics task size statistic row: %w", err)
				}
				value.SampleCount, err = int64Count("task size sample count", count)
				if err != nil {
					return err
				}
				if len(quantiles) != 4 {
					return fmt.Errorf("task size query returned %d quantiles, expected 4", len(quantiles))
				}
				value.Start = value.Start.UTC()
				value.P50, value.P90, value.P95, value.P99 = quantiles[0], quantiles[1], quantiles[2], quantiles[3]
				values = append(values, value)
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate tenant mail analytics task size statistics: %w", err)
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return values, nil
}
