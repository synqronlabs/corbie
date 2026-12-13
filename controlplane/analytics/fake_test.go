// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"

	db "corbie.sh/store/postgres/gen"
)

// fakeQueryer answers the operations a test exercises. An operation a test does not set returns the
// zero result; its error is returned when set.
type fakeQueryer struct {
	timeSeries      []TimeBucket
	timeSeriesFor   func(Window) []TimeBucket
	timeSeriesErr   error
	ranking         ListenerRanking
	rankingErr      error
	listenerBuckets []TimeBucket
	listenerErr     error
	breakdown       BreakdownResult
	breakdownErr    error
	series          []SeriesValue
	seriesErr       error
	lifecycle       LifecycleResult
	lifecycleErr    error
	domain          DomainLifecycleResult
	domainErr       error
	heatmap         []HeatmapCell
	heatmapErr      error
	sizes           []TaskSizeBucket
	sizesErr        error

	// deadlineSeen records whether the last query carried a deadline.
	deadlineSeen bool
	// entered and release, when set, block the first time-series query until release is closed.
	entered chan<- struct{}
	release <-chan struct{}
	// tenantSeen records the tenant the last query filtered by.
	tenantSeen uuid.UUID
	// breakdownQuery and domainQuery record the last query parameters.
	breakdownQuery MetricQuery
	domainQuery    DomainQuery
	seriesQuery    MetricQuery
}

func (f *fakeQueryer) record(ctx context.Context, tenantID uuid.UUID) {
	_, f.deadlineSeen = ctx.Deadline()
	f.tenantSeen = tenantID
}

func (f *fakeQueryer) TimeSeries(ctx context.Context, tenantID uuid.UUID, window Window, _ Granularity) ([]TimeBucket, error) {
	f.record(ctx, tenantID)
	if f.entered != nil && f.release != nil {
		f.entered <- struct{}{}
		<-f.release
	}
	if f.timeSeriesFor != nil {
		return f.timeSeriesFor(window), f.timeSeriesErr
	}
	return f.timeSeries, f.timeSeriesErr
}

func (f *fakeQueryer) ListenerOverview(ctx context.Context, tenantID, _ uuid.UUID, _ Window, _ Granularity) ([]TimeBucket, error) {
	f.record(ctx, tenantID)
	return f.listenerBuckets, f.listenerErr
}

func (f *fakeQueryer) ListenerBreakdown(ctx context.Context, tenantID uuid.UUID, _ Window, _ int) (ListenerRanking, error) {
	f.record(ctx, tenantID)
	return f.ranking, f.rankingErr
}

func (f *fakeQueryer) Breakdown(ctx context.Context, tenantID uuid.UUID, query MetricQuery) (BreakdownResult, error) {
	f.record(ctx, tenantID)
	f.breakdownQuery = query
	return f.breakdown, f.breakdownErr
}

func (f *fakeQueryer) Series(ctx context.Context, tenantID uuid.UUID, query MetricQuery) ([]SeriesValue, error) {
	f.record(ctx, tenantID)
	f.seriesQuery = query
	return f.series, f.seriesErr
}

func (f *fakeQueryer) Lifecycle(ctx context.Context, tenantID uuid.UUID, _ Window, _ time.Time, _ Granularity) (LifecycleResult, error) {
	f.record(ctx, tenantID)
	return f.lifecycle, f.lifecycleErr
}

func (f *fakeQueryer) DomainLifecycle(ctx context.Context, tenantID uuid.UUID, query DomainQuery) (DomainLifecycleResult, error) {
	f.record(ctx, tenantID)
	f.domainQuery = query
	return f.domain, f.domainErr
}

func (f *fakeQueryer) ActivityHeatmap(ctx context.Context, tenantID uuid.UUID, _ Window) ([]HeatmapCell, error) {
	f.record(ctx, tenantID)
	return f.heatmap, f.heatmapErr
}

func (f *fakeQueryer) TaskSizeStatistics(ctx context.Context, tenantID uuid.UUID, _ Window, _ Granularity) ([]TaskSizeBucket, error) {
	f.record(ctx, tenantID)
	return f.sizes, f.sizesErr
}

// fakeListeners answers listener lookups inside the workspace only.
type fakeListeners struct {
	listeners []db.Listener
	err       error
}

func (f *fakeListeners) GetListenerByTenant(_ context.Context, arg db.GetListenerByTenantParams) (db.Listener, error) {
	if f.err != nil {
		return db.Listener{}, f.err
	}
	for _, listener := range f.listeners {
		if listener.ID == arg.ID && listener.TenantID == arg.TenantID {
			return listener, nil
		}
	}
	return db.Listener{}, pgx.ErrNoRows
}
