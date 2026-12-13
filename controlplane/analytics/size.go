// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"fmt"
	"math"
	"time"

	"corbie.sh/controlplane/tenant"
)

// TaskSizes is the zero-filled task-size distribution per UTC bucket.
type TaskSizes struct {
	Interval  Interval
	QueriedAt time.Time
	Buckets   []TaskSizeBucket
}

// TaskSizeStatistics returns the task-created message-size statistics over the interval. A bucket
// with no samples has a zero sample count, so its statistics are placeholders rather than
// observations.
func (s *Service) TaskSizeStatistics(ctx context.Context, t tenant.Tenant, in IntervalInput) (TaskSizes, error) {
	interval, err := validateInterval(in.Start, in.End)
	if err != nil {
		return TaskSizes{}, err
	}
	release, err := s.acquire()
	if err != nil {
		return TaskSizes{}, err
	}
	defer release()
	queryCtx, cancel := context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()

	raw, err := s.analytics.TaskSizeStatistics(queryCtx, t.ID, interval.Window, interval.Granularity)
	if err != nil {
		return TaskSizes{}, s.queryFailed(ctx, "query mail analytics task size statistics", t.ID, err)
	}
	buckets, err := completeTaskSizes(raw, interval)
	if err != nil {
		return TaskSizes{}, err
	}
	return TaskSizes{Interval: interval, QueriedAt: s.now().UTC(), Buckets: buckets}, nil
}

// completeTaskSizes validates the query's buckets and zero-fills the interval.
func completeTaskSizes(raw []TaskSizeBucket, interval Interval) ([]TaskSizeBucket, error) {
	byStart := make(map[time.Time]TaskSizeBucket, len(raw))
	for _, bucket := range raw {
		if bucket.SampleCount < 0 || invalidSizeStatistic(bucket) {
			return nil, fmt.Errorf("%w: the task size statistics returned an invalid count or percentile", ErrRepresentation)
		}
		start := bucket.Start.UTC()
		if start.Before(interval.Start) || !start.Before(interval.End) || !start.Equal(start.Truncate(interval.Step)) {
			return nil, fmt.Errorf("%w: the task size statistics returned an out-of-range bucket", ErrRepresentation)
		}
		if _, exists := byStart[start]; exists {
			return nil, fmt.Errorf("%w: the task size statistics returned a duplicate bucket", ErrRepresentation)
		}
		bucket.Start = start
		byStart[start] = bucket
	}
	buckets := make([]TaskSizeBucket, 0, int(interval.End.Sub(interval.Start)/interval.Step))
	for start := interval.Start; start.Before(interval.End); start = start.Add(interval.Step) {
		bucket := byStart[start]
		bucket.Start = start
		buckets = append(buckets, bucket)
	}
	return buckets, nil
}

// invalidSizeStatistic reports a statistic that is not a finite, non-negative byte count.
func invalidSizeStatistic(value TaskSizeBucket) bool {
	for _, number := range []float64{value.Average, value.P50, value.P90, value.P95, value.P99} {
		if number < 0 || math.IsNaN(number) || math.IsInf(number, 0) {
			return true
		}
	}
	return false
}
