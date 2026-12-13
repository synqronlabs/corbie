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

// CountBin is one bounded distribution bucket.
type CountBin struct {
	Key   string
	Count int64
}

// LatencyStatistic is one latency metric's observed percentiles. The percentiles are zero when the
// sample count is zero; the API reports them as null.
type LatencyStatistic struct {
	SampleCount int64
	P50         float64
	P90         float64
	P95         float64
	P99         float64
}

// LatencyMetric is a latency statistic with its distribution.
type LatencyMetric struct {
	Statistic    LatencyStatistic
	Distribution []CountBin
}

// OutcomeLatency is terminal latency for one terminal outcome.
type OutcomeLatency struct {
	Outcome string
	Metric  LatencyMetric
}

// SizeLatency is terminal latency for one fixed message-size bin.
type SizeLatency struct {
	SizeBin   string
	Statistic LatencyStatistic
}

// LifecycleBucket is one origin-time bucket of the task cohort.
type LifecycleBucket struct {
	Start           time.Time
	Created         int64
	Attempted       int64
	MultiAttempt    int64
	FirstAttempt    LatencyStatistic
	Successful      LatencyStatistic
	TerminalOutcome LatencyStatistic
}

// LifecycleResult is the task cohort's funnel, retry, latency, and content aggregates.
type LifecycleResult struct {
	CreatedTasks             int64
	OriginEligibleTasks      int64
	AttemptedTasks           int64
	TerminalTasks            int64
	MultiAttemptTasks        int64
	TaskCount                int64
	LogicalMessageCount      int64
	RenderedContentTaskCount int64
	UniqueRenderedContent    int64
	FirstAttempt             LatencyMetric
	Successful               LatencyMetric
	TerminalOutcome          LatencyMetric
	FinalAttemptDistribution []CountBin
	TasksPerMessage          []CountBin
	TimeSeries               []LifecycleBucket
	LatencyBySize            []SizeLatency
	TerminalByOutcome        []OutcomeLatency
}

// Lifecycle returns the task-cohort lifecycle, latency, retry, and content aggregates. Hashes and
// message references are aggregated server-side and never returned as identifiers.
func (s *Store) Lifecycle(ctx context.Context, tenantID uuid.UUID, window Window, observationEnd time.Time, granularity Granularity) (LifecycleResult, error) {
	if err := s.validateQuery(tenantID, window.Start, window.End); err != nil {
		return LifecycleResult{}, err
	}
	if err := validateLifecycleRange(window.Start, window.End, observationEnd); err != nil {
		return LifecycleResult{}, err
	}
	if granularity != GranularityHour && granularity != GranularityDay {
		return LifecycleResult{}, fmt.Errorf("unsupported mail analytics granularity %q", granularity)
	}
	args := []any{tenantID, window.Start.UTC(), window.End.UTC(), window.Start.UTC(), observationEnd.UTC()}
	result, err := s.lifecycleSummary(ctx, args)
	if err != nil {
		return LifecycleResult{}, err
	}
	if result.FinalAttemptDistribution, err = s.lifecycleCountBins(ctx, finalAttemptSQL(s.database), args); err != nil {
		return LifecycleResult{}, err
	}
	if result.TasksPerMessage, err = s.lifecycleCountBins(ctx, tasksPerMessageSQL(s.database), args); err != nil {
		return LifecycleResult{}, err
	}
	if err := s.lifecycleLatencyBins(ctx, &result, args); err != nil {
		return LifecycleResult{}, err
	}
	if result.TerminalByOutcome, err = s.lifecycleOutcomeLatency(ctx, args); err != nil {
		return LifecycleResult{}, err
	}
	if result.TimeSeries, err = s.lifecycleTimeSeries(ctx, granularity, args); err != nil {
		return LifecycleResult{}, err
	}
	if result.LatencyBySize, err = s.lifecycleSizeLatency(ctx, args); err != nil {
		return LifecycleResult{}, err
	}
	return result, nil
}

func (s *Store) lifecycleSummary(ctx context.Context, args []any) (LifecycleResult, error) {
	var raw [12]uint64
	var first, successful, terminal []float64
	err := s.conn.QueryRow(ctx, lifecycleSummarySQL(s.database), args...).Scan(
		&raw[0], &raw[1], &raw[2], &raw[3], &raw[4], &raw[5], &raw[6], &raw[7], &raw[8], &raw[9], &raw[10], &raw[11],
		&first, &successful, &terminal,
	)
	if err != nil {
		return LifecycleResult{}, fmt.Errorf("query tenant mail analytics lifecycle summary: %w", err)
	}
	values := make([]int64, len(raw))
	for i, value := range raw {
		values[i], err = int64Count("lifecycle aggregate", value)
		if err != nil {
			return LifecycleResult{}, err
		}
	}
	firstStats, err := latencyStatistic(values[9], first)
	if err != nil {
		return LifecycleResult{}, err
	}
	successStats, err := latencyStatistic(values[10], successful)
	if err != nil {
		return LifecycleResult{}, err
	}
	terminalStats, err := latencyStatistic(values[11], terminal)
	if err != nil {
		return LifecycleResult{}, err
	}
	return LifecycleResult{
		CreatedTasks: values[0], OriginEligibleTasks: values[1], AttemptedTasks: values[2],
		TerminalTasks: values[3], MultiAttemptTasks: values[5], TaskCount: values[0],
		LogicalMessageCount: values[6], RenderedContentTaskCount: values[7], UniqueRenderedContent: values[8],
		FirstAttempt:    LatencyMetric{Statistic: firstStats},
		Successful:      LatencyMetric{Statistic: successStats},
		TerminalOutcome: LatencyMetric{Statistic: terminalStats},
	}, nil
}

func (s *Store) lifecycleCountBins(ctx context.Context, query string, args []any) ([]CountBin, error) {
	var bins []CountBin
	err := s.queryRows(ctx, "tenant mail analytics lifecycle distribution", query, args,
		func(rows chdriver.Rows) error {
			for rows.Next() {
				var key string
				var count uint64
				if err := rows.Scan(&key, &count); err != nil {
					return fmt.Errorf("scan tenant mail analytics lifecycle distribution: %w", err)
				}
				converted, err := int64Count("lifecycle distribution count", count)
				if err != nil {
					return err
				}
				bins = append(bins, CountBin{Key: key, Count: converted})
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate tenant mail analytics lifecycle distribution: %w", err)
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return bins, nil
}

func (s *Store) lifecycleLatencyBins(ctx context.Context, result *LifecycleResult, args []any) error {
	return s.queryRows(ctx, "tenant mail analytics latency distribution", latencyDistributionSQL(s.database), args,
		func(rows chdriver.Rows) error {
			for rows.Next() {
				var name, key string
				var count uint64
				if err := rows.Scan(&name, &key, &count); err != nil {
					return fmt.Errorf("scan tenant mail analytics latency distribution: %w", err)
				}
				converted, err := int64Count("latency distribution count", count)
				if err != nil {
					return err
				}
				bin := CountBin{Key: key, Count: converted}
				switch name {
				case "first_attempt":
					result.FirstAttempt.Distribution = append(result.FirstAttempt.Distribution, bin)
				case "successful_delivery":
					result.Successful.Distribution = append(result.Successful.Distribution, bin)
				case "terminal_outcome":
					result.TerminalOutcome.Distribution = append(result.TerminalOutcome.Distribution, bin)
				default:
					return fmt.Errorf("analytics query returned unknown latency metric %q", name)
				}
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate tenant mail analytics latency distribution: %w", err)
			}
			return nil
		})
}

func (s *Store) lifecycleTimeSeries(ctx context.Context, granularity Granularity, args []any) ([]LifecycleBucket, error) {
	query, err := lifecycleTimeSeriesSQL(s.database, granularity)
	if err != nil {
		return nil, err
	}
	var buckets []LifecycleBucket
	err = s.queryRows(ctx, "tenant mail analytics lifecycle time series", query, args,
		func(rows chdriver.Rows) error {
			for rows.Next() {
				bucket, err := scanLifecycleBucket(rows)
				if err != nil {
					return err
				}
				buckets = append(buckets, bucket)
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate tenant mail analytics lifecycle time-series rows: %w", err)
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return buckets, nil
}

// scanLifecycleBucket scans one origin-time bucket and its latency statistics.
func scanLifecycleBucket(rows chdriver.Rows) (LifecycleBucket, error) {
	var start time.Time
	var raw [6]uint64
	var first, successful, terminal []float64
	if err := rows.Scan(&start, &raw[0], &raw[1], &raw[2], &raw[3], &raw[4], &raw[5], &first, &successful, &terminal); err != nil {
		return LifecycleBucket{}, fmt.Errorf("scan tenant mail analytics lifecycle time-series row: %w", err)
	}
	values := make([]int64, len(raw))
	for i, value := range raw {
		converted, err := int64Count("lifecycle time-series aggregate", value)
		if err != nil {
			return LifecycleBucket{}, err
		}
		values[i] = converted
	}
	firstStats, err := latencyStatistic(values[3], first)
	if err != nil {
		return LifecycleBucket{}, err
	}
	successStats, err := latencyStatistic(values[4], successful)
	if err != nil {
		return LifecycleBucket{}, err
	}
	terminalStats, err := latencyStatistic(values[5], terminal)
	if err != nil {
		return LifecycleBucket{}, err
	}
	return LifecycleBucket{
		Start: start.UTC(), Created: values[0], Attempted: values[1], MultiAttempt: values[2],
		FirstAttempt: firstStats, Successful: successStats, TerminalOutcome: terminalStats,
	}, nil
}

func (s *Store) lifecycleSizeLatency(ctx context.Context, args []any) ([]SizeLatency, error) {
	var groups []SizeLatency
	err := s.queryRows(ctx, "tenant mail analytics size latency", sizeLatencySQL(s.database), args,
		func(rows chdriver.Rows) error {
			for rows.Next() {
				var key string
				var count uint64
				var quantiles []float64
				if err := rows.Scan(&key, &count, &quantiles); err != nil {
					return fmt.Errorf("scan tenant mail analytics size latency: %w", err)
				}
				converted, err := int64Count("size-latency sample count", count)
				if err != nil {
					return err
				}
				statistic, err := latencyStatistic(converted, quantiles)
				if err != nil {
					return err
				}
				groups = append(groups, SizeLatency{SizeBin: key, Statistic: statistic})
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate tenant mail analytics size latency: %w", err)
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return groups, nil
}

func (s *Store) lifecycleOutcomeLatency(ctx context.Context, args []any) ([]OutcomeLatency, error) {
	var groups []OutcomeLatency
	err := s.queryRows(ctx, "tenant mail analytics outcome latency", outcomeLatencySQL(s.database), args,
		func(rows chdriver.Rows) error {
			for rows.Next() {
				group, err := scanOutcomeLatency(rows)
				if err != nil {
					return err
				}
				groups = append(groups, group)
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate tenant mail analytics outcome latency: %w", err)
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return groups, nil
}

// scanOutcomeLatency scans one terminal outcome's latency and its fixed-bin distribution.
func scanOutcomeLatency(rows chdriver.Rows) (OutcomeLatency, error) {
	var outcome string
	var sampleCount uint64
	var quantiles []float64
	var distribution []uint64
	if err := rows.Scan(&outcome, &sampleCount, &quantiles, &distribution); err != nil {
		return OutcomeLatency{}, fmt.Errorf("scan tenant mail analytics outcome latency: %w", err)
	}
	converted, err := int64Count("outcome latency sample count", sampleCount)
	if err != nil {
		return OutcomeLatency{}, err
	}
	statistic, err := latencyStatistic(converted, quantiles)
	if err != nil {
		return OutcomeLatency{}, fmt.Errorf("convert %q outcome latency: %w", outcome, err)
	}
	if len(distribution) != len(lifecycleBins) {
		return OutcomeLatency{}, fmt.Errorf("outcome latency query returned %d bins, expected %d", len(distribution), len(lifecycleBins))
	}
	metric := LatencyMetric{Statistic: statistic}
	for i, count := range distribution {
		if count == 0 {
			continue
		}
		convertedCount, err := int64Count("outcome latency bin count", count)
		if err != nil {
			return OutcomeLatency{}, err
		}
		metric.Distribution = append(metric.Distribution, CountBin{Key: lifecycleBins[i], Count: convertedCount})
	}
	return OutcomeLatency{Outcome: outcome, Metric: metric}, nil
}

// latencyStatistic builds one latency statistic, requiring the four quantiles when there are
// samples.
func latencyStatistic(sampleCount int64, quantiles []float64) (LatencyStatistic, error) {
	if sampleCount == 0 {
		return LatencyStatistic{}, nil
	}
	if len(quantiles) != 4 {
		return LatencyStatistic{}, fmt.Errorf("latency query returned %d quantiles, expected 4", len(quantiles))
	}
	return LatencyStatistic{SampleCount: sampleCount, P50: quantiles[0], P90: quantiles[1], P95: quantiles[2], P99: quantiles[3]}, nil
}
