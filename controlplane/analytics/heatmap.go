// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"fmt"
	"time"

	"corbie.sh/controlplane/tenant"
)

// Heatmap is the UTC task-activity heatmap: exactly 168 zero-filled cells, Monday 1 through
// Sunday 7, hour 0 through 23.
type Heatmap struct {
	Interval  Interval
	QueriedAt time.Time
	Cells     []HeatmapCell
}

// ActivityHeatmap returns the tenant's created egress tasks per ISO weekday and UTC hour.
func (s *Service) ActivityHeatmap(ctx context.Context, t tenant.Tenant, in IntervalInput) (Heatmap, error) {
	interval, err := validateInterval(in.Start, in.End)
	if err != nil {
		return Heatmap{}, err
	}
	release, err := s.acquire()
	if err != nil {
		return Heatmap{}, err
	}
	defer release()
	queryCtx, cancel := context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()

	raw, err := s.analytics.ActivityHeatmap(queryCtx, t.ID, interval.Window)
	if err != nil {
		return Heatmap{}, s.queryFailed(ctx, "query mail analytics activity heatmap", t.ID, err)
	}
	cells, err := completeHeatmap(raw)
	if err != nil {
		return Heatmap{}, err
	}
	return Heatmap{Interval: interval, QueriedAt: s.now().UTC(), Cells: cells}, nil
}

// completeHeatmap zero-fills the sparse observed cells into the contract's fixed 168.
func completeHeatmap(raw []HeatmapCell) ([]HeatmapCell, error) {
	var counts [7][24]int64
	for _, cell := range raw {
		if cell.ISOWeekday < 1 || cell.ISOWeekday > 7 || cell.Hour < 0 || cell.Hour > 23 || cell.Tasks < 0 {
			return nil, fmt.Errorf("%w: the activity heatmap returned an invalid weekday, hour, or task count", ErrRepresentation)
		}
		counts[cell.ISOWeekday-1][cell.Hour] = cell.Tasks
	}
	cells := make([]HeatmapCell, 0, 168)
	for weekday := 1; weekday <= 7; weekday++ {
		for hour := range 24 {
			cells = append(cells, HeatmapCell{ISOWeekday: weekday, Hour: hour, Tasks: counts[weekday-1][hour]})
		}
	}
	return cells, nil
}
