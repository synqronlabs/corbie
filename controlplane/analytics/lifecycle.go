// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"fmt"
	"time"

	"corbie.sh/controlplane/tenant"
)

// Cohort is the task cohort's created and origin-eligible size.
type Cohort struct {
	CreatedTasks        int64
	OriginEligibleTasks int64
}

// Funnel is the task cohort's created, attempted, and terminal reach.
type Funnel struct {
	CreatedTasks   int64
	AttemptedTasks int64
	TerminalTasks  int64
}

// Retry is the cohort's attempt distribution.
type Retry struct {
	AttemptedTasks    int64
	MultiAttemptTasks int64
	Distribution      []CountBin
}

// LatencySet is the cohort's observed latency by stage and by terminal outcome.
type LatencySet struct {
	FirstAttempt       LatencyMetric
	SuccessfulDelivery LatencyMetric
	TerminalOutcome    LatencyMetric
	TerminalByOutcome  []OutcomeLatency
}

// MessageContent is the cohort's logical-message and rendered-content aggregates.
type MessageContent struct {
	TaskCount                int64
	LogicalMessageCount      int64
	RenderedContentTaskCount int64
	UniqueRenderedContent    int64
	TasksPerMessage          []CountBin
}

// Lifecycle is the task cohort's lifecycle analytics.
type Lifecycle struct {
	Interval       Interval
	ObservationEnd time.Time
	QueriedAt      time.Time
	Cohort         Cohort
	Funnel         Funnel
	Retry          Retry
	Latency        LatencySet
	TimeSeries     []LifecycleBucket
	LatencyBySize  []SizeLatency
	MessageContent MessageContent
}

// LifecycleInput is the lifecycle operation's request.
type LifecycleInput struct {
	Start          time.Time
	End            time.Time
	ObservationEnd time.Time
}

// Lifecycle returns the fixed task-cohort analytics needed for lifecycle reach, retries, observed
// latency, and message/content aggregates. The cohort is read at the granularity the interval
// selects, and lifecycle facts are observed through the observation end.
func (s *Service) Lifecycle(ctx context.Context, t tenant.Tenant, in LifecycleInput) (Lifecycle, error) {
	interval, err := validateInterval(in.Start, in.End)
	if err != nil {
		return Lifecycle{}, err
	}
	observationEnd, err := validateObservationEnd(in.ObservationEnd, interval)
	if err != nil {
		return Lifecycle{}, err
	}
	release, err := s.acquire()
	if err != nil {
		return Lifecycle{}, err
	}
	defer release()
	queryCtx, cancel := context.WithTimeout(ctx, s.lifecycleTimeout)
	defer cancel()

	result, err := s.analytics.Lifecycle(queryCtx, t.ID, interval.Window, observationEnd, interval.Granularity)
	if err != nil {
		return Lifecycle{}, s.queryFailed(ctx, "query mail analytics lifecycle", t.ID, err)
	}
	buckets, err := completeLifecycleBuckets(result.TimeSeries, interval)
	if err != nil {
		return Lifecycle{}, err
	}
	if len(result.TerminalByOutcome) > 4 {
		return Lifecycle{}, fmt.Errorf("%w: the terminal outcome latency exceeds its result limit", ErrRepresentation)
	}
	return Lifecycle{
		Interval: interval, ObservationEnd: observationEnd, QueriedAt: s.now().UTC(),
		Cohort: Cohort{CreatedTasks: result.CreatedTasks, OriginEligibleTasks: result.OriginEligibleTasks},
		Funnel: Funnel{CreatedTasks: result.CreatedTasks, AttemptedTasks: result.AttemptedTasks, TerminalTasks: result.TerminalTasks},
		Retry: Retry{
			AttemptedTasks: result.AttemptedTasks, MultiAttemptTasks: result.MultiAttemptTasks,
			Distribution: result.FinalAttemptDistribution,
		},
		Latency: LatencySet{
			FirstAttempt: result.FirstAttempt, SuccessfulDelivery: result.Successful,
			TerminalOutcome: result.TerminalOutcome, TerminalByOutcome: result.TerminalByOutcome,
		},
		TimeSeries:    buckets,
		LatencyBySize: result.LatencyBySize,
		MessageContent: MessageContent{
			TaskCount: result.TaskCount, LogicalMessageCount: result.LogicalMessageCount,
			RenderedContentTaskCount: result.RenderedContentTaskCount,
			UniqueRenderedContent:    result.UniqueRenderedContent,
			TasksPerMessage:          result.TasksPerMessage,
		},
	}, nil
}

// validateObservationEnd checks the observation end and the cohort bounds the lifecycle operations
// share.
func validateObservationEnd(observationEnd time.Time, interval Interval) (time.Time, error) {
	if _, offset := observationEnd.Zone(); offset != 0 {
		return time.Time{}, errObservationUTC
	}
	observationEnd = observationEnd.UTC()
	if err := validateLifecycleRange(interval.Start, interval.End, observationEnd); err != nil {
		return time.Time{}, err
	}
	return observationEnd, nil
}

// completeLifecycleBuckets validates the query's buckets and zero-fills the cohort's interval.
func completeLifecycleBuckets(raw []LifecycleBucket, interval Interval) ([]LifecycleBucket, error) {
	byStart := make(map[time.Time]LifecycleBucket, len(raw))
	for _, bucket := range raw {
		start := bucket.Start.UTC()
		if start.Before(interval.Start) || !start.Before(interval.End) || !start.Equal(start.Truncate(interval.Step)) {
			return nil, fmt.Errorf("%w: the lifecycle query returned an out-of-range bucket", ErrRepresentation)
		}
		if _, exists := byStart[start]; exists {
			return nil, fmt.Errorf("%w: the lifecycle query returned a duplicate bucket", ErrRepresentation)
		}
		byStart[start] = bucket
	}
	buckets := make([]LifecycleBucket, 0, int(interval.End.Sub(interval.Start)/interval.Step))
	for start := interval.Start; start.Before(interval.End); start = start.Add(interval.Step) {
		bucket := byStart[start]
		bucket.Start = start
		buckets = append(buckets, bucket)
	}
	return buckets, nil
}
