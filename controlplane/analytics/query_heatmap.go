// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"fmt"

	"uuid"

	chdriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// HeatmapCell is one observed ISO weekday and UTC hour count.
type HeatmapCell struct {
	ISOWeekday int
	Hour       int
	Tasks      int64
}

// ActivityHeatmap returns the sparse observed UTC weekday/hour task counts for created egress
// tasks. The service zero-fills the 168 cells.
func (s *Store) ActivityHeatmap(ctx context.Context, tenantID uuid.UUID, window Window) ([]HeatmapCell, error) {
	if err := s.validateQuery(tenantID, window.Start, window.End); err != nil {
		return nil, err
	}
	var cells []HeatmapCell
	err := s.queryRows(ctx, "tenant mail analytics activity heatmap", heatmapSQL(s.database),
		[]any{tenantID, window.Start.UTC(), window.End.UTC()},
		func(rows chdriver.Rows) error {
			for rows.Next() {
				var weekday, hour uint8
				var tasks uint64
				if err := rows.Scan(&weekday, &hour, &tasks); err != nil {
					return fmt.Errorf("scan tenant mail analytics activity-heatmap row: %w", err)
				}
				count, err := int64Count("activity heatmap task count", tasks)
				if err != nil {
					return err
				}
				cells = append(cells, HeatmapCell{ISOWeekday: int(weekday), Hour: int(hour), Tasks: count})
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate tenant mail analytics activity-heatmap rows: %w", err)
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return cells, nil
}
