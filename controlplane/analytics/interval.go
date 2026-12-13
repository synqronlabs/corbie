// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"fmt"
	"math"
	"time"
)

// Granularity is the server-selected UTC bucket size of an analytics series.
type Granularity string

const (
	// GranularityHour groups facts into UTC calendar hours.
	GranularityHour Granularity = "hour"
	// GranularityDay groups facts into UTC calendar days.
	GranularityDay Granularity = "day"
)

const (
	// maxRange is the longest overview interval the contract allows.
	maxRange = 31 * 24 * time.Hour
	// hourlyThreshold is the longest interval bucketed by hour; anything longer buckets by day.
	hourlyThreshold = 72 * time.Hour
	// maxBuckets is the contract's time_series maxItems.
	maxBuckets = 72
)

// Window is a validated analytics interval: start-inclusive and end-exclusive, in UTC.
type Window struct {
	Start time.Time
	End   time.Time
}

// Interval is a validated analytics interval with the bucket size the server chose for it.
type Interval struct {
	Window
	Granularity Granularity
	Step        time.Duration
}

// validateInterval applies the contract's interval rules: zero UTC offset, start before end, at most
// 31 days, hourly buckets up to 72 hours and daily buckets beyond, with both boundaries aligned to
// the chosen bucket size.
func validateInterval(start, end time.Time) (Interval, error) {
	if _, startOffset := start.Zone(); startOffset != 0 {
		return Interval{}, errIntervalUTC
	}
	if _, endOffset := end.Zone(); endOffset != 0 {
		return Interval{}, errIntervalUTC
	}
	start, end = start.UTC(), end.UTC()
	if !start.Before(end) {
		return Interval{}, errIntervalOrder
	}
	duration := end.Sub(start)
	if duration > maxRange {
		return Interval{}, errIntervalTooLong
	}
	granularity, step := GranularityDay, 24*time.Hour
	if duration <= hourlyThreshold {
		granularity, step = GranularityHour, time.Hour
	}
	if !start.Equal(start.Truncate(step)) || !end.Equal(end.Truncate(step)) {
		if granularity == GranularityHour {
			return Interval{}, errIntervalHourAlign
		}
		return Interval{}, errIntervalDayAlign
	}
	return Interval{Window: Window{Start: start, End: end}, Granularity: granularity, Step: step}, nil
}

// validateLifecycleRange applies the cohort rules shared by the lifecycle and domain-lifecycle
// operations: the observation horizon ends after the cohort, the cohort spans at most seven days,
// and the horizon spans at most eight days from the cohort's start.
func validateLifecycleRange(start, end, observationEnd time.Time) error {
	if observationEnd.Before(end) {
		return errObservationBefore
	}
	if end.Sub(start) > 7*24*time.Hour {
		return errCohortTooLong
	}
	if observationEnd.Sub(start) > 8*24*time.Hour {
		return errObservationTooLong
	}
	return nil
}

// Bucket is one completed UTC calendar bucket of the overview time series.
type Bucket struct {
	Start   time.Time
	End     time.Time
	Metrics Metrics
}

// completeBuckets zero-fills the query's sparse buckets so they exactly partition the interval, and
// returns their sum. A bucket outside the interval, a repeated bucket, or an interval that is not a
// whole number of steps is a representation failure, not a caller error.
func completeBuckets(raw []TimeBucket, interval Interval) ([]Bucket, Metrics, error) {
	if interval.Step <= 0 || interval.End.Sub(interval.Start)%interval.Step != 0 {
		return nil, Metrics{}, fmt.Errorf("%w: the bucket interval is invalid", ErrRepresentation)
	}
	byStart := make(map[time.Time]Metrics, len(raw))
	for _, bucket := range raw {
		start := bucket.Start.UTC()
		if start.Before(interval.Start) || !start.Before(interval.End) || !start.Equal(start.Truncate(interval.Step)) {
			return nil, Metrics{}, fmt.Errorf("%w: the query returned an out-of-range bucket", ErrRepresentation)
		}
		if _, exists := byStart[start]; exists {
			return nil, Metrics{}, fmt.Errorf("%w: the query returned a duplicate bucket", ErrRepresentation)
		}
		byStart[start] = bucket.Metrics
	}
	buckets := make([]Bucket, 0, int(interval.End.Sub(interval.Start)/interval.Step))
	var summary Metrics
	for start := interval.Start; start.Before(interval.End); start = start.Add(interval.Step) {
		metrics := byStart[start]
		var err error
		summary, err = addMetrics(summary, metrics)
		if err != nil {
			return nil, Metrics{}, err
		}
		buckets = append(buckets, Bucket{Start: start, End: start.Add(interval.Step), Metrics: metrics})
	}
	if len(buckets) > maxBuckets {
		return nil, Metrics{}, fmt.Errorf("%w: the interval has %d buckets, the contract allows %d", ErrRepresentation, len(buckets), maxBuckets)
	}
	return buckets, summary, nil
}

// addMetrics sums two buckets, refusing to overflow the API's signed integer.
func addMetrics(left, right Metrics) (Metrics, error) {
	sums := [][2]int64{
		{left.AcceptedSubmission, right.AcceptedSubmission}, {left.AcceptedMTA, right.AcceptedMTA},
		{left.EgressTasks, right.EgressTasks}, {left.DataBytes, right.DataBytes}, {left.UsageUnits, right.UsageUnits},
		{left.Succeeded, right.Succeeded}, {left.Failed, right.Failed}, {left.Expired, right.Expired},
		{left.Suppressed, right.Suppressed}, {left.SMTPSuccessful, right.SMTPSuccessful},
		{left.SMTPTemporary, right.SMTPTemporary}, {left.SMTPPermanent, right.SMTPPermanent},
		{left.FeedbackDSN, right.FeedbackDSN}, {left.FeedbackARF, right.FeedbackARF},
		{left.FeedbackUnsubscribe, right.FeedbackUnsubscribe}, {left.FeedbackTraining, right.FeedbackTraining},
		{left.SuppressionsApplied, right.SuppressionsApplied},
	}
	summed := make([]int64, len(sums))
	for i, pair := range sums {
		value, err := addCounts(pair[0], pair[1])
		if err != nil {
			return Metrics{}, err
		}
		summed[i] = value
	}
	return Metrics{
		AcceptedSubmission: summed[0], AcceptedMTA: summed[1], EgressTasks: summed[2],
		DataBytes: summed[3], UsageUnits: summed[4], Succeeded: summed[5], Failed: summed[6],
		Expired: summed[7], Suppressed: summed[8], SMTPSuccessful: summed[9], SMTPTemporary: summed[10],
		SMTPPermanent: summed[11], FeedbackDSN: summed[12], FeedbackARF: summed[13],
		FeedbackUnsubscribe: summed[14], FeedbackTraining: summed[15], SuppressionsApplied: summed[16],
	}, nil
}

// representationError is a query result the contract cannot represent.
func representationError(detail string) error {
	return fmt.Errorf("%w: %s", ErrRepresentation, detail)
}

// addCounts sums non-negative counts, refusing to overflow the API's signed integer.
func addCounts(values ...int64) (int64, error) {
	var total int64
	for _, value := range values {
		if value < 0 || total > math.MaxInt64-value {
			return 0, fmt.Errorf("%w: analytics counts exceed the API integer range", ErrRepresentation)
		}
		total += value
	}
	return total, nil
}

// int64Count converts a ClickHouse unsigned count into the API's signed integer.
func int64Count(name string, value uint64) (int64, error) {
	if value > math.MaxInt64 {
		return 0, fmt.Errorf("%w: %s exceeds the API integer range", ErrRepresentation, name)
	}
	return int64(value), nil
}
