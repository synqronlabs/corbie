// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"fmt"
	"sort"
	"time"

	"uuid"

	"corbie.sh/controlplane/tenant"
)

// MetricInput is a breakdown's or series' request.
type MetricInput struct {
	Start     time.Time
	End       time.Time
	Metric    string
	Dimension string
	Limit     int
}

// BreakdownItem is one ranked dimension value as the response shows it.
type BreakdownItem struct {
	Key           string
	DisplayName   string
	ResourceState ResourceState
	Value         int64
}

// Breakdown is the bounded ranking of one metric by one dimension, with the complete total and the
// tasks the ranking omits.
type Breakdown struct {
	Interval  Interval
	QueriedAt time.Time
	Metric    string
	Dimension string
	Limit     int32
	Total     int64
	Items     []BreakdownItem
	Other     int64
}

// SeriesItem is one dimension value's completed time series.
type SeriesItem struct {
	Key           string
	DisplayName   string
	ResourceState ResourceState
	Points        []SeriesPoint
}

// SeriesPoint is one value in a series item.
type SeriesPoint struct {
	Start time.Time
	End   time.Time
	Value int64
}

// Series is one additive metric grouped into UTC buckets by one compatible dimension.
type Series struct {
	Interval  Interval
	QueriedAt time.Time
	Metric    string
	Dimension string
	Limit     int32
	Items     []SeriesItem
}

// Breakdown returns a deterministically ranked, bounded breakdown of one allow-listed metric by one
// compatible dimension, including an "other" value for everything the ranking omits.
func (s *Service) Breakdown(ctx context.Context, t tenant.Tenant, in MetricInput) (Breakdown, error) {
	interval, err := validateInterval(in.Start, in.End)
	if err != nil {
		return Breakdown{}, err
	}
	if err := s.validateMetricInput(in, ErrInvalidBreakdown); err != nil {
		return Breakdown{}, err
	}
	release, err := s.acquire()
	if err != nil {
		return Breakdown{}, err
	}
	defer release()
	queryCtx, cancel := context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()

	result, err := s.analytics.Breakdown(queryCtx, t.ID, MetricQuery{
		Window: interval.Window, Metric: in.Metric, Dimension: in.Dimension, Limit: in.Limit,
	})
	if err != nil {
		return Breakdown{}, s.queryFailed(ctx, "query mail analytics breakdown", t.ID, err)
	}
	items, err := s.breakdownItems(ctx, t.ID, in.Dimension, result)
	if err != nil {
		return Breakdown{}, err
	}
	var ranked int64
	for _, item := range items {
		next, err := addCounts(ranked, item.Value)
		if err != nil {
			return Breakdown{}, err
		}
		if next > result.Total {
			return Breakdown{}, fmt.Errorf("%w: the breakdown ranking exceeds the complete total", ErrRepresentation)
		}
		ranked = next
	}
	return Breakdown{
		Interval: interval, QueriedAt: s.now().UTC(), Metric: in.Metric, Dimension: in.Dimension,
		Limit: int32(in.Limit), // #nosec G115 -- the limit is validated between 1 and 20.
		Total: result.Total, Items: items, Other: result.Total - ranked,
	}, nil
}

// breakdownItems converts the ranking and names the listeners a listener breakdown refers to.
func (s *Service) breakdownItems(ctx context.Context, tenantID uuid.UUID, dimensionName string, result BreakdownResult) ([]BreakdownItem, error) {
	items := make([]BreakdownItem, len(result.Items))
	for i, item := range result.Items {
		if item.Value < 0 || item.Value > result.Total {
			return nil, fmt.Errorf("%w: the breakdown returned an invalid value or total", ErrRepresentation)
		}
		items[i] = BreakdownItem{
			Key: item.Key, DisplayName: humanizeKey(item.Key), ResourceState: ResourceNotApplicable, Value: item.Value,
		}
		if dimensionName == "listener" {
			identity, err := s.breakdownListener(ctx, tenantID, item.Key)
			if err != nil {
				return nil, s.listenerLookupFailed(ctx, tenantID, err)
			}
			items[i].DisplayName = identity.DisplayName
			items[i].ResourceState = identity.State
		}
	}
	return items, nil
}

// breakdownListener names the listener a breakdown key refers to.
func (s *Service) breakdownListener(ctx context.Context, tenantID uuid.UUID, key string) (ListenerIdentity, error) {
	listenerID, err := uuid.Parse(key)
	if err != nil {
		return ListenerIdentity{}, fmt.Errorf("parse analytics listener id: %w", err)
	}
	return s.resolveListener(ctx, tenantID, listenerID)
}

// Series returns zero-filled UTC series for one allow-listed additive metric and compatible
// dimension, with everything past the caller's limit grouped into "other".
func (s *Service) Series(ctx context.Context, t tenant.Tenant, in MetricInput) (Series, error) {
	interval, err := validateInterval(in.Start, in.End)
	if err != nil {
		return Series{}, err
	}
	if err := s.validateMetricInput(in, ErrInvalidSeries); err != nil {
		return Series{}, err
	}
	release, err := s.acquire()
	if err != nil {
		return Series{}, err
	}
	defer release()
	queryCtx, cancel := context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()

	values, err := s.analytics.Series(queryCtx, t.ID, MetricQuery{
		Window: interval.Window, Metric: in.Metric, Dimension: in.Dimension,
		Limit: in.Limit, Granularity: interval.Granularity,
	})
	if err != nil {
		return Series{}, s.queryFailed(ctx, "query mail analytics series", t.ID, err)
	}
	items, err := s.seriesItems(ctx, t.ID, in.Dimension, interval, values, in.Limit)
	if err != nil {
		return Series{}, err
	}
	return Series{
		Interval: interval, QueriedAt: s.now().UTC(), Metric: in.Metric, Dimension: in.Dimension,
		Limit: int32(in.Limit), // #nosec G115 -- the limit is validated between 1 and 20.
		Items: items,
	}, nil
}

// seriesItems groups the sparse values by key, validates their buckets, and zero-fills each key's
// points.
func (s *Service) seriesItems(ctx context.Context, tenantID uuid.UUID, dimensionName string, interval Interval, values []SeriesValue, limit int) ([]SeriesItem, error) {
	byKey := make(map[string]map[time.Time]int64, limit+1)
	for _, value := range values {
		start := value.Start.UTC()
		if value.Value < 0 || start.Before(interval.Start) || !start.Before(interval.End) || !start.Equal(start.Truncate(interval.Step)) {
			return nil, fmt.Errorf("%w: the series returned a negative value or an invalid bucket", ErrRepresentation)
		}
		buckets := byKey[value.Key]
		if buckets == nil {
			buckets = make(map[time.Time]int64, 1)
			byKey[value.Key] = buckets
		}
		if _, exists := buckets[start]; exists {
			return nil, fmt.Errorf("%w: the series returned a duplicate key and bucket", ErrRepresentation)
		}
		buckets[start] = value.Value
	}
	if len(byKey) > limit+1 {
		return nil, fmt.Errorf("%w: the series exceeds the requested category limit", ErrRepresentation)
	}
	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	items := make([]SeriesItem, 0, len(keys))
	for _, key := range keys {
		item := SeriesItem{Key: key, DisplayName: humanizeKey(key), ResourceState: ResourceNotApplicable}
		if dimensionName == "listener" && key != "other" {
			identity, err := s.breakdownListener(ctx, tenantID, key)
			if err != nil {
				return nil, s.listenerLookupFailed(ctx, tenantID, err)
			}
			item.DisplayName = identity.DisplayName
			item.ResourceState = identity.State
		}
		for start := interval.Start; start.Before(interval.End); start = start.Add(interval.Step) {
			item.Points = append(item.Points, SeriesPoint{Start: start, End: start.Add(interval.Step), Value: byKey[key][start]})
		}
		items = append(items, item)
	}
	return items, nil
}

// validateMetricInput checks the limit and the metric-dimension pair before any query runs.
func (s *Service) validateMetricInput(in MetricInput, kind error) error {
	if in.Limit < 1 || in.Limit > 20 {
		return errInvalidLimit
	}
	if _, _, err := plan(in.Metric, in.Dimension); err != nil {
		return fmt.Errorf("%w: %w", kind, err)
	}
	return nil
}
