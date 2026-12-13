// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// errLedgerDown is a query failure the store would report as a wrapped error.
var errLedgerDown = errors.New("ledger down")

// dbListener is a listener row the fake listener store knows.
func dbListener(id, tenantID uuid.UUID) []db.Listener {
	return []db.Listener{{ID: id, TenantID: tenantID, DisplayName: "listener"}}
}

func newTestHandler(t *testing.T, svc *Service) *Handler {
	t.Helper()
	problems, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	return NewHandler(svc, problems)
}

func workspaceContext(workspace tenant.Tenant) context.Context {
	return tenant.WithTenant(context.Background(), workspace)
}

func TestOverviewMapsTheFixedMetricsAndListenerRanking(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	listenerID := uuid.New()
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{
		timeSeries: []TimeBucket{{Start: start, Metrics: Metrics{
			AcceptedSubmission: 2, AcceptedMTA: 3, EgressTasks: 4, DataBytes: 100, UsageUnits: 4,
			Succeeded: 3, Failed: 1, Expired: 1, Suppressed: 2,
			SMTPSuccessful: 5, SMTPTemporary: 6, SMTPPermanent: 7,
			FeedbackDSN: 1, FeedbackARF: 1, FeedbackUnsubscribe: 1, FeedbackTraining: 1, SuppressionsApplied: 8,
		}}},
		ranking: ListenerRanking{Items: []ListenerTasks{{ListenerID: listenerID, Tasks: 4}}, TotalTasks: 10},
	}
	handler := newTestHandler(t, newTestService(t, queryer, &fakeListeners{
		listeners: dbListener(listenerID, workspace.ID),
	}))

	res, err := handler.GetMailAnalyticsOverview(workspaceContext(workspace), gen.GetMailAnalyticsOverviewParams{StartAt: start, EndAt: start.Add(time.Hour)})
	require.NoError(t, err)

	ok, isOK := res.(*gen.MailAnalyticsOverviewHeaders)
	require.True(t, isOK)
	response := ok.Response
	assert.Equal(t, start, response.StartAt)
	assert.Equal(t, start.Add(time.Hour), response.EndAt)
	assert.Equal(t, gen.MailAnalyticsOverviewBucketGranularityHour, response.BucketGranularity)
	assert.Equal(t, testNow, response.QueriedAt)
	assert.NotEmpty(t, response.EventualConsistencyNotice)

	metrics := response.Summary
	assert.EqualValues(t, 5, metrics.AcceptedMessages.Total)
	assert.EqualValues(t, 2, metrics.AcceptedMessages.Submission)
	assert.EqualValues(t, 3, metrics.AcceptedMessages.Mta)
	assert.EqualValues(t, 4, metrics.EgressTasks)
	assert.EqualValues(t, 4, metrics.UsageUnits)
	assert.EqualValues(t, 3, metrics.TerminalOutcomes.Succeeded)
	assert.EqualValues(t, 2, metrics.TerminalOutcomes.Suppressed)
	assert.EqualValues(t, 3, metrics.DeliverySuccessRate.Numerator)
	assert.EqualValues(t, 5, metrics.DeliverySuccessRate.Denominator)
	rate, hasRate := metrics.DeliverySuccessRate.Value.Get()
	require.True(t, hasRate)
	assert.InDelta(t, 0.6, rate, 0.000001)
	assert.EqualValues(t, 1, metrics.Feedback.Dsn)
	assert.EqualValues(t, 1, metrics.Feedback.OneClickUnsubscribe)
	assert.EqualValues(t, 8, metrics.SuppressionsApplied)

	require.Len(t, response.TimeSeries, 1)
	assert.Equal(t, start, response.TimeSeries[0].BucketStart)
	assert.Equal(t, start.Add(time.Hour), response.TimeSeries[0].BucketEnd)

	breakdown := response.ListenerBreakdown
	assert.EqualValues(t, 10, breakdown.TotalEgressTasks)
	assert.EqualValues(t, 10, breakdown.Limit)
	require.Len(t, breakdown.Items, 1)
	assert.Equal(t, stdUUID(listenerID), breakdown.Items[0].ListenerID)
	assert.Equal(t, gen.MailAnalyticsListenerBreakdownItemListenerStateCurrent, breakdown.Items[0].ListenerState)
	assert.EqualValues(t, 6, breakdown.OtherEgressTasks)
}

func TestMetricsReportANullRateWithoutATerminalCount(t *testing.T) {
	metrics, err := metricsToAPI(Metrics{})
	require.NoError(t, err)
	assert.True(t, metrics.DeliverySuccessRate.Value.IsNull())
	assert.EqualValues(t, 0, metrics.DeliverySuccessRate.Denominator)
}

func TestOverviewInvalidIntervalMapsToTheContractProblem(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 30, 0, 0, time.UTC)
	handler := newTestHandler(t, newTestService(t, &fakeQueryer{}, nil))

	res, err := handler.GetMailAnalyticsOverview(workspaceContext(workspace), gen.GetMailAnalyticsOverviewParams{StartAt: start, EndAt: start.Add(time.Hour)})
	require.NoError(t, err)

	bad, isBad := res.(*gen.BadRequestHeaders)
	require.True(t, isBad)
	assert.Equal(t, "invalid_analytics_interval", bad.Response.Code)
	detail, ok := bad.Response.Detail.Get()
	require.True(t, ok)
	assert.Contains(t, detail, "hour boundaries")
}

func TestOverviewQueryFailureMapsToServiceUnavailable(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	handler := newTestHandler(t, newTestService(t, &fakeQueryer{timeSeriesErr: errLedgerDown}, nil))

	res, err := handler.GetMailAnalyticsOverview(workspaceContext(workspace), gen.GetMailAnalyticsOverviewParams{StartAt: start, EndAt: start.Add(time.Hour)})
	require.NoError(t, err)

	unavailable, isUnavailable := res.(*gen.ServiceUnavailableHeaders)
	require.True(t, isUnavailable)
	assert.Equal(t, "mail_analytics_query_failed", unavailable.Response.Code)
}

func TestBreakdownUnsupportedPairMapsToItsProblem(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	handler := newTestHandler(t, newTestService(t, &fakeQueryer{}, nil))

	res, err := handler.GetMailAnalyticsBreakdown(workspaceContext(workspace), gen.GetMailAnalyticsBreakdownParams{
		StartAt: start, EndAt: start.Add(time.Hour),
		Metric: gen.MailAnalyticsBreakdownMetricEgressTasks, Dimension: gen.MailAnalyticsBreakdownDimensionSMTPStatusCode,
	})
	require.NoError(t, err)
	bad, isBad := res.(*gen.BadRequestHeaders)
	require.True(t, isBad)
	assert.Equal(t, "invalid_analytics_breakdown", bad.Response.Code)
}

func TestSeriesUnsupportedPairMapsToItsProblem(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	handler := newTestHandler(t, newTestService(t, &fakeQueryer{}, nil))

	res, err := handler.GetMailAnalyticsSeries(workspaceContext(workspace), gen.GetMailAnalyticsSeriesParams{
		StartAt: start, EndAt: start.Add(time.Hour),
		Metric: gen.MailAnalyticsBreakdownMetricApplicationStatuses, Dimension: gen.MailAnalyticsBreakdownDimensionSMTPStatusCode,
		Limit: gen.NewOptInt32(5),
	})
	require.NoError(t, err)
	bad, isBad := res.(*gen.BadRequestHeaders)
	require.True(t, isBad)
	assert.Equal(t, "invalid_analytics_series", bad.Response.Code)
}

func TestBreakdownMapsItemsAndTheOtherValue(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{breakdown: BreakdownResult{
		Items: []BreakdownValue{{Key: "MAIL_DIRECTION_OUTBOUND", Value: 3}}, Total: 5,
	}}
	handler := newTestHandler(t, newTestService(t, queryer, nil))

	res, err := handler.GetMailAnalyticsBreakdown(workspaceContext(workspace), gen.GetMailAnalyticsBreakdownParams{
		StartAt: start, EndAt: start.Add(time.Hour),
		Metric: gen.MailAnalyticsBreakdownMetricEgressTasks, Dimension: gen.MailAnalyticsBreakdownDimensionDirection,
		Limit: gen.NewOptInt32(5),
	})
	require.NoError(t, err)
	ok, isOK := res.(*gen.MailAnalyticsBreakdownHeaders)
	require.True(t, isOK)
	assert.EqualValues(t, 5, ok.Response.Total)
	assert.EqualValues(t, 2, ok.Response.Other)
	assert.EqualValues(t, 5, ok.Response.Limit)
	assert.Equal(t, gen.MailAnalyticsBreakdownDimensionDirection, ok.Response.Dimension)
	require.Len(t, ok.Response.Items, 1)
	assert.Equal(t, "DIRECTION OUTBOUND", ok.Response.Items[0].DisplayName)
	assert.Equal(t, gen.MailAnalyticsBreakdownItemResourceStateNotApplicable, ok.Response.Items[0].ResourceState)
}

func TestSeriesMapsPointsAndListenerStates(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	listenerID := uuid.New()
	unknown := uuid.New()
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{series: []SeriesValue{
		{Start: start, Key: listenerID.String(), Value: 2},
		{Start: start, Key: unknown.String(), Value: 1},
		{Start: start, Key: "other", Value: 4},
	}}
	handler := newTestHandler(t, newTestService(t, queryer, &fakeListeners{
		listeners: dbListener(listenerID, workspace.ID),
	}))

	res, err := handler.GetMailAnalyticsSeries(workspaceContext(workspace), gen.GetMailAnalyticsSeriesParams{
		StartAt: start, EndAt: start.Add(time.Hour),
		Metric: gen.MailAnalyticsBreakdownMetricEgressTasks, Dimension: gen.MailAnalyticsBreakdownDimensionListener,
		Limit: gen.NewOptInt32(2),
	})
	require.NoError(t, err)
	ok, isOK := res.(*gen.MailAnalyticsSeriesHeaders)
	require.True(t, isOK)
	require.Len(t, ok.Response.Series, 3)
	states := map[string]gen.MailAnalyticsSeriesItemResourceState{}
	for _, item := range ok.Response.Series {
		states[item.Key] = item.ResourceState
		assert.Len(t, item.Points, 1)
	}
	assert.Equal(t, gen.MailAnalyticsSeriesItemResourceStateCurrent, states[listenerID.String()])
	assert.Equal(t, gen.MailAnalyticsSeriesItemResourceStateDeletedOrUnknown, states[unknown.String()])
	assert.Equal(t, gen.MailAnalyticsSeriesItemResourceStateNotApplicable, states["other"])
}

func TestHeatmapMapsTheFixedCells(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	handler := newTestHandler(t, newTestService(t, &fakeQueryer{heatmap: []HeatmapCell{{ISOWeekday: 2, Hour: 3, Tasks: 9}}}, nil))

	res, err := handler.GetMailAnalyticsActivityHeatmap(workspaceContext(workspace), gen.GetMailAnalyticsActivityHeatmapParams{StartAt: start, EndAt: start.Add(time.Hour)})
	require.NoError(t, err)
	ok, isOK := res.(*gen.MailAnalyticsActivityHeatmapHeaders)
	require.True(t, isOK)
	assert.Equal(t, gen.MailAnalyticsActivityHeatmapTimezoneUTC, ok.Response.Timezone)
	assert.Equal(t, gen.MailAnalyticsActivityHeatmapMetricEgressTasks, ok.Response.Metric)
	require.Len(t, ok.Response.Cells, 168)
	assert.EqualValues(t, 9, ok.Response.Cells[27].EgressTasks)
}

func TestTaskSizeStatisticsMapsZeroSampleBuckets(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{sizes: []TaskSizeBucket{
		{Start: start.Add(time.Hour), SampleCount: 2, Average: 1124, P50: 1000, P90: 1200, P95: 1210, P99: 1220},
	}}
	handler := newTestHandler(t, newTestService(t, queryer, nil))

	res, err := handler.GetMailAnalyticsTaskSizeStatistics(workspaceContext(workspace), gen.GetMailAnalyticsTaskSizeStatisticsParams{StartAt: start, EndAt: start.Add(2 * time.Hour)})
	require.NoError(t, err)
	ok, isOK := res.(*gen.MailAnalyticsTaskSizeStatisticsHeaders)
	require.True(t, isOK)
	require.Len(t, ok.Response.Buckets, 2)
	assert.EqualValues(t, 0, ok.Response.Buckets[0].SampleCount)
	assert.EqualValues(t, 2, ok.Response.Buckets[1].SampleCount)
	assert.EqualValues(t, 1124, ok.Response.Buckets[1].AverageBytes)
	assert.Equal(t, gen.MailAnalyticsTaskSizeStatisticsBucketGranularityHour, ok.Response.BucketGranularity)
}

func TestListenerOverviewMapsAnUnknownListener(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	listenerID := uuid.New()
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{listenerBuckets: []TimeBucket{{Start: start, Metrics: Metrics{EgressTasks: 2, Succeeded: 1, Failed: 1}}}}
	handler := newTestHandler(t, newTestService(t, queryer, nil))

	res, err := handler.GetMailAnalyticsListenerOverview(workspaceContext(workspace), gen.GetMailAnalyticsListenerOverviewParams{
		StartAt: start, EndAt: start.Add(time.Hour), ListenerID: stdUUID(listenerID),
	})
	require.NoError(t, err)
	ok, isOK := res.(*gen.MailAnalyticsListenerOverviewHeaders)
	require.True(t, isOK)
	assert.Equal(t, gen.MailAnalyticsListenerIdentityListenerStateDeletedOrUnknown, ok.Response.Listener.ListenerState)
	assert.Equal(t, deletedListenerName, ok.Response.Listener.DisplayName)
	assert.EqualValues(t, 2, ok.Response.Summary.EgressTasks)
	rate, hasRate := ok.Response.Summary.DeliverySuccessRate.Value.Get()
	require.True(t, hasRate)
	assert.InDelta(t, 0.5, rate, 0.000001)
	require.Len(t, ok.Response.TimeSeries, 1)
}

func TestComparisonMapsBothPeriods(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{timeSeriesFor: func(window Window) []TimeBucket {
		value := int64(2)
		if window.Start.Before(start) {
			value = 1
		}
		return []TimeBucket{{Start: window.Start, Metrics: Metrics{EgressTasks: value}}}
	}}
	handler := newTestHandler(t, newTestService(t, queryer, nil))

	res, err := handler.GetMailAnalyticsComparison(workspaceContext(workspace), gen.GetMailAnalyticsComparisonParams{StartAt: start, EndAt: start.Add(time.Hour)})
	require.NoError(t, err)
	ok, isOK := res.(*gen.MailAnalyticsComparisonHeaders)
	require.True(t, isOK)
	assert.Equal(t, start, ok.Response.Current.StartAt)
	assert.Equal(t, start.Add(-time.Hour), ok.Response.Preceding.StartAt)
	assert.EqualValues(t, 2, ok.Response.Current.Metrics.EgressTasks)
	assert.EqualValues(t, 1, ok.Response.Preceding.Metrics.EgressTasks)
}

func TestDomainLifecycleMapsRatesAndFailureStatuses(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{domain: DomainLifecycleResult{
		TotalCreated: 5,
		Items: []DomainLifecycleItem{{
			RecipientDomain: "example.com", Created: 3, Succeeded: 2, Failed: 1, Retried: 1, Terminal: 3,
			SuccessfulLatency: LatencyStatistic{SampleCount: 2, P50: 100, P90: 200, P95: 210, P99: 220},
		}},
		FailureStatuses: []DomainFailureStatus{{SMTPStatusCode: 550, EnhancedStatusCode: "5.1.1", Count: 1}},
	}}
	handler := newTestHandler(t, newTestService(t, queryer, nil))

	res, err := handler.GetMailAnalyticsDomainLifecycle(workspaceContext(workspace), gen.GetMailAnalyticsDomainLifecycleParams{
		StartAt: start, EndAt: start.Add(time.Hour), ObservationEndAt: start.Add(2 * time.Hour),
	})
	require.NoError(t, err)
	ok, isOK := res.(*gen.MailAnalyticsDomainLifecycleHeaders)
	require.True(t, isOK)
	assert.EqualValues(t, 2, ok.Response.OtherCreatedTasks)
	require.Len(t, ok.Response.Items, 1)
	item := ok.Response.Items[0]
	assert.EqualValues(t, 2, item.DeliverySuccessRate.Numerator)
	assert.EqualValues(t, 3, item.DeliverySuccessRate.Denominator)
	success, hasSuccess := item.DeliverySuccessRate.Value.Get()
	require.True(t, hasSuccess)
	assert.InDelta(t, 2.0/3.0, success, 0.000001)
	assert.EqualValues(t, 1, item.RetryRate.Numerator)
	assert.EqualValues(t, 3, item.RetryRate.Denominator)
	assert.EqualValues(t, 100, item.SuccessfulDeliveryLatency.P50Ms.Or(0))
	require.Len(t, ok.Response.FailureStatuses, 1)
	assert.Equal(t, "unknown", ok.Response.FailureStatuses[0].Channel)
	assert.EqualValues(t, 550, ok.Response.FailureStatuses[0].SMTPStatusCode)
}

func TestLifecycleObservationBeforeTheCohortMapsToTheIntervalProblem(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	handler := newTestHandler(t, newTestService(t, &fakeQueryer{}, nil))

	res, err := handler.GetMailAnalyticsLifecycle(workspaceContext(workspace), gen.GetMailAnalyticsLifecycleParams{
		StartAt: start, EndAt: start.Add(2 * time.Hour), ObservationEndAt: start.Add(time.Hour),
	})
	require.NoError(t, err)
	bad, isBad := res.(*gen.BadRequestHeaders)
	require.True(t, isBad)
	assert.Equal(t, "invalid_analytics_interval", bad.Response.Code)
}

func TestOverviewWithoutAStoreMapsToUnavailable(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	handler := newTestHandler(t, newTestService(t, nil, nil))

	res, err := handler.GetMailAnalyticsOverview(workspaceContext(workspace), gen.GetMailAnalyticsOverviewParams{StartAt: start, EndAt: start.Add(time.Hour)})
	require.NoError(t, err)
	unavailable, isUnavailable := res.(*gen.ServiceUnavailableHeaders)
	require.True(t, isUnavailable)
	assert.Equal(t, "mail_analytics_unavailable", unavailable.Response.Code)
}

func TestLifecycleMapsLatencyBinsRatiosAndObservationHours(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{lifecycle: LifecycleResult{
		CreatedTasks: 4, AttemptedTasks: 3, TerminalTasks: 2, MultiAttemptTasks: 1,
		TaskCount: 4, LogicalMessageCount: 2, RenderedContentTaskCount: 3, UniqueRenderedContent: 1,
		FirstAttempt: LatencyMetric{
			Statistic:    LatencyStatistic{SampleCount: 2, P50: 60, P90: 120, P95: 130, P99: 140},
			Distribution: []CountBin{{Key: "under_1s", Count: 2}},
		},
		TerminalByOutcome: []OutcomeLatency{{
			Outcome: "succeeded",
			Metric:  LatencyMetric{Statistic: LatencyStatistic{SampleCount: 1, P50: 300}},
		}},
		LatencyBySize: []SizeLatency{{
			SizeBin:   "under_10_kib",
			Statistic: LatencyStatistic{SampleCount: 1, P50: 300},
		}},
		TimeSeries: []LifecycleBucket{{Start: start, Created: 4, Attempted: 3, MultiAttempt: 1}},
	}}
	handler := newTestHandler(t, newTestService(t, queryer, nil))

	res, err := handler.GetMailAnalyticsLifecycle(workspaceContext(workspace), gen.GetMailAnalyticsLifecycleParams{
		StartAt: start, EndAt: start.Add(time.Hour), ObservationEndAt: start.Add(3 * time.Hour),
	})
	require.NoError(t, err)
	ok, isOK := res.(*gen.MailAnalyticsLifecycleHeaders)
	require.True(t, isOK)
	response := ok.Response

	assert.EqualValues(t, 3, response.Cohort.ObservationHours)
	assert.EqualValues(t, 1, response.Retry.Rate.Numerator)
	assert.EqualValues(t, 3, response.Retry.Rate.Denominator)
	require.Len(t, response.Latency.FirstAttempt.Distribution, 1)
	assert.Equal(t, "Under 1 second", response.Latency.FirstAttempt.Distribution[0].Label)
	require.Len(t, response.Latency.TerminalByOutcome, 1)
	assert.Equal(t, gen.MailAnalyticsOutcomeLatencyOutcomeSucceeded, response.Latency.TerminalByOutcome[0].Outcome)
	p50, hasP50 := response.Latency.FirstAttempt.P50Ms.Get()
	require.True(t, hasP50)
	assert.EqualValues(t, 60, p50)
	require.Len(t, response.LatencyBySize, 1)
	assert.Equal(t, gen.MailAnalyticsLatencyBySizeSizeBinUnder10Kib, response.LatencyBySize[0].SizeBin)
	require.Len(t, response.TimeSeries, 1)
	assert.EqualValues(t, 4, response.TimeSeries[0].CreatedTasks)

	content := response.MessageContent
	assert.EqualValues(t, 4, content.TaskCount)
	assert.EqualValues(t, 2, content.TasksPerMessage.Value.Or(0))
	assert.EqualValues(t, 3, content.TasksPerRenderedContent.Value.Or(0))
}

func TestLifecycleUnknownSizeBinMapsToTheRepresentationProblem(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{lifecycle: LifecycleResult{
		LatencyBySize: []SizeLatency{{SizeBin: "not_a_bin"}},
	}}
	handler := newTestHandler(t, newTestService(t, queryer, nil))

	res, err := handler.GetMailAnalyticsLifecycle(workspaceContext(workspace), gen.GetMailAnalyticsLifecycleParams{
		StartAt: start, EndAt: start.Add(time.Hour), ObservationEndAt: start.Add(time.Hour),
	})
	require.NoError(t, err)
	internal, isInternal := res.(*gen.InternalServerErrorHeaders)
	require.True(t, isInternal)
	assert.Equal(t, "mail_analytics_response_failed", internal.Response.Code)
}
