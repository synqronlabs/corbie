// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"time"

	"uuid"

	"corbie.sh/controlplane/tenant"
)

// IntervalInput is an operation's requested analytics interval.
type IntervalInput struct {
	Start time.Time
	End   time.Time
}

// Overview is the tenant overview: the completed time series, its summary, and the bounded listener
// ranking.
type Overview struct {
	Interval  Interval
	QueriedAt time.Time
	Summary   Metrics
	Buckets   []Bucket
	Listeners ListenerBreakdown
}

// Period is one side of a comparison.
type Period struct {
	Start   time.Time
	End     time.Time
	Metrics Metrics
}

// Comparison is the requested interval beside the immediately preceding interval of equal duration.
type Comparison struct {
	QueriedAt time.Time
	Current   Period
	Preceding Period
}

// ListenerInput is a listener overview's request.
type ListenerInput struct {
	Start      time.Time
	End        time.Time
	ListenerID uuid.UUID
}

// ListenerOverview is one listener's overview: its identity, the completed time series, and the
// summary.
type ListenerOverview struct {
	Interval  Interval
	QueriedAt time.Time
	Listener  ListenerIdentity
	Summary   Metrics
	Buckets   []Bucket
}

// Overview returns the tenant's fixed analytics summary, completed time series, and bounded listener
// ranking.
func (s *Service) Overview(ctx context.Context, t tenant.Tenant, in IntervalInput) (Overview, error) {
	interval, err := validateInterval(in.Start, in.End)
	if err != nil {
		return Overview{}, err
	}
	release, err := s.acquire()
	if err != nil {
		return Overview{}, err
	}
	defer release()
	queryCtx, cancel := context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()

	raw, err := s.analytics.TimeSeries(queryCtx, t.ID, interval.Window, interval.Granularity)
	if err != nil {
		return Overview{}, s.queryFailed(ctx, "query mail analytics time series", t.ID, err)
	}
	buckets, summary, err := completeBuckets(raw, interval)
	if err != nil {
		return Overview{}, err
	}
	ranking, err := s.analytics.ListenerBreakdown(queryCtx, t.ID, interval.Window, listenerLimit)
	if err != nil {
		return Overview{}, s.queryFailed(ctx, "query mail analytics listener breakdown", t.ID, err)
	}
	listeners, err := s.listenerBreakdown(ctx, t.ID, ranking)
	if err != nil {
		return Overview{}, err
	}
	return Overview{
		Interval: interval, QueriedAt: s.now().UTC(), Summary: summary, Buckets: buckets, Listeners: listeners,
	}, nil
}

// Comparison returns the requested interval's metrics beside those of the immediately preceding
// interval of equal duration.
func (s *Service) Comparison(ctx context.Context, t tenant.Tenant, in IntervalInput) (Comparison, error) {
	interval, err := validateInterval(in.Start, in.End)
	if err != nil {
		return Comparison{}, err
	}
	preceding := Interval{
		Window:      Window{Start: interval.Start.Add(-interval.End.Sub(interval.Start)), End: interval.Start},
		Granularity: interval.Granularity, Step: interval.Step,
	}
	release, err := s.acquire()
	if err != nil {
		return Comparison{}, err
	}
	defer release()
	queryCtx, cancel := context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()

	current, err := s.periodSummary(queryCtx, t.ID, interval)
	if err != nil {
		return Comparison{}, err
	}
	previous, err := s.periodSummary(queryCtx, t.ID, preceding)
	if err != nil {
		return Comparison{}, err
	}
	return Comparison{
		QueriedAt: s.now().UTC(),
		Current:   Period{Start: interval.Start, End: interval.End, Metrics: current},
		Preceding: Period{Start: preceding.Start, End: preceding.End, Metrics: previous},
	}, nil
}

// periodSummary reads one comparison period's buckets and returns their sum.
func (s *Service) periodSummary(ctx context.Context, tenantID uuid.UUID, interval Interval) (Metrics, error) {
	raw, err := s.analytics.TimeSeries(ctx, tenantID, interval.Window, interval.Granularity)
	if err != nil {
		return Metrics{}, s.queryFailed(ctx, "query mail analytics comparison", tenantID, err)
	}
	_, summary, err := completeBuckets(raw, interval)
	return summary, err
}

// ListenerOverview returns one listener's summary and completed time series. A listener the
// workspace no longer has is reported as deleted_or_unknown with whatever facts remain.
func (s *Service) ListenerOverview(ctx context.Context, t tenant.Tenant, in ListenerInput) (ListenerOverview, error) {
	interval, err := validateInterval(in.Start, in.End)
	if err != nil {
		return ListenerOverview{}, err
	}
	release, err := s.acquire()
	if err != nil {
		return ListenerOverview{}, err
	}
	defer release()
	queryCtx, cancel := context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()

	raw, err := s.analytics.ListenerOverview(queryCtx, t.ID, in.ListenerID, interval.Window, interval.Granularity)
	if err != nil {
		return ListenerOverview{}, s.queryFailed(ctx, "query mail analytics listener overview", t.ID, err)
	}
	buckets, summary, err := completeBuckets(raw, interval)
	if err != nil {
		return ListenerOverview{}, err
	}
	identity, err := s.resolveListener(ctx, t.ID, in.ListenerID)
	if err != nil {
		return ListenerOverview{}, s.listenerLookupFailed(ctx, t.ID, err)
	}
	return ListenerOverview{
		Interval: interval, QueriedAt: s.now().UTC(), Listener: identity, Summary: summary, Buckets: buckets,
	}, nil
}
