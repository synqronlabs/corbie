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

	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

var testNow = time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

// newTestService builds a Service over q with a fixed clock and a listener store that knows the
// listeners the test seeds.
func newTestService(t *testing.T, q Queryer, listeners ListenerReader) *Service {
	t.Helper()
	if listeners == nil {
		listeners = &fakeListeners{}
	}
	svc, err := NewService(Options{
		Analytics: q, Listeners: listeners, Logger: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return testNow },
	})
	require.NoError(t, err)
	return svc
}

func TestNewServiceRequiresListenersAndLogger(t *testing.T) {
	_, err := NewService(Options{})
	require.Error(t, err)

	_, err = NewService(Options{Listeners: &fakeListeners{}})
	require.Error(t, err)

	// Analytics is optional: a control plane without ClickHouse still serves the rest of the API.
	svc, err := NewService(Options{Listeners: &fakeListeners{}, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	require.NotNil(t, svc)
}

func TestOverviewZeroFillsTotalsAndRanksListeners(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	current := uuid.New()
	currentRow := db.Listener{ID: current, TenantID: workspace.ID, DisplayName: "outbound"}
	unknown := uuid.New()
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{
		timeSeries: []TimeBucket{{
			Start:   start.Add(time.Hour),
			Metrics: Metrics{EgressTasks: 3, DataBytes: 1200, Succeeded: 2, Failed: 1, UsageUnits: 4},
		}},
		ranking: ListenerRanking{
			Items:      []ListenerTasks{{ListenerID: current, Tasks: 3}, {ListenerID: unknown, Tasks: 2}},
			TotalTasks: 10,
		},
	}
	svc := newTestService(t, queryer, &fakeListeners{listeners: []db.Listener{currentRow}})

	result, err := svc.Overview(context.Background(), workspace, IntervalInput{Start: start, End: start.Add(2 * time.Hour)})
	require.NoError(t, err)

	assert.Equal(t, workspace.ID, queryer.tenantSeen)
	assert.True(t, queryer.deadlineSeen, "the operation's queries carry a deadline")
	assert.Equal(t, testNow, result.QueriedAt)
	require.Len(t, result.Buckets, 2)
	assert.EqualValues(t, 0, result.Buckets[0].Metrics.EgressTasks)
	assert.EqualValues(t, 3, result.Buckets[1].Metrics.EgressTasks)
	assert.EqualValues(t, 3, result.Summary.EgressTasks)
	assert.EqualValues(t, 4, result.Summary.UsageUnits)
	assert.EqualValues(t, 1200, result.Summary.DataBytes)

	require.Len(t, result.Listeners.Items, 2)
	assert.Equal(t, "outbound", result.Listeners.Items[0].DisplayName)
	assert.Equal(t, ResourceCurrent, result.Listeners.Items[0].State)
	assert.Equal(t, deletedListenerName, result.Listeners.Items[1].DisplayName)
	assert.Equal(t, ResourceDeletedOrUnknown, result.Listeners.Items[1].State)
	assert.EqualValues(t, 10, result.Listeners.TotalTasks)
	assert.EqualValues(t, 5, result.Listeners.OtherTasks)
	assert.EqualValues(t, listenerLimit, result.Listeners.Limit)
}

func TestOverviewNamesOnlyTheWorkspaceListeners(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	listenerID := uuid.New()
	otherTenant := db.Listener{ID: listenerID, TenantID: uuid.New(), DisplayName: "someone else's"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{ranking: ListenerRanking{
		Items: []ListenerTasks{{ListenerID: listenerID, Tasks: 1}}, TotalTasks: 1,
	}}
	svc := newTestService(t, queryer, &fakeListeners{listeners: []db.Listener{otherTenant}})

	result, err := svc.Overview(context.Background(), workspace, IntervalInput{Start: start, End: start.Add(time.Hour)})
	require.NoError(t, err)
	require.Len(t, result.Listeners.Items, 1)
	assert.Equal(t, ResourceDeletedOrUnknown, result.Listeners.Items[0].State)
	assert.Equal(t, deletedListenerName, result.Listeners.Items[0].DisplayName)
}

func TestOverviewAnswersUnavailableWithoutAQueryer(t *testing.T) {
	svc := newTestService(t, nil, nil)
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

	_, err := svc.Overview(context.Background(), tenant.Tenant{ID: uuid.New()}, IntervalInput{Start: start, End: start.Add(time.Hour)})
	require.ErrorIs(t, err, ErrUnavailable)
}

func TestOverviewAnswersBusyWhileASlotIsRunning(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	queryer := &fakeQueryer{entered: entered, release: release}
	svc, err := NewService(Options{
		Analytics: queryer, Listeners: &fakeListeners{}, Logger: slog.New(slog.DiscardHandler),
		Slots: 1, Now: func() time.Time { return testNow },
	})
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, runErr := svc.Overview(context.Background(), workspace, IntervalInput{Start: start, End: start.Add(time.Hour)})
		done <- runErr
	}()
	<-entered

	_, err = svc.Overview(context.Background(), workspace, IntervalInput{Start: start, End: start.Add(time.Hour)})
	require.ErrorIs(t, err, ErrBusy)

	close(release)
	require.NoError(t, <-done)
}

func TestOverviewMapsAQueryFailureToTheUnavailableProblem(t *testing.T) {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{timeSeriesErr: errors.New("ledger down")}
	svc := newTestService(t, queryer, nil)

	_, err := svc.Overview(context.Background(), tenant.Tenant{ID: uuid.New()}, IntervalInput{Start: start, End: start.Add(time.Hour)})
	require.ErrorIs(t, err, ErrQueryFailed)
	require.ErrorContains(t, err, "ledger down")
}

func TestOverviewRejectsAnInvalidIntervalBeforeQuerying(t *testing.T) {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{}
	svc := newTestService(t, queryer, nil)

	_, err := svc.Overview(context.Background(), tenant.Tenant{ID: uuid.New()}, IntervalInput{Start: start, End: start.Add(90 * time.Minute)})
	require.ErrorIs(t, err, ErrInvalidInterval)
	assert.Equal(t, uuid.Nil(), queryer.tenantSeen, "an invalid interval never reaches the ledger")
}

func TestBreakdownRanksAndReportsTheRemainder(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{breakdown: BreakdownResult{
		Items: []BreakdownValue{{Key: "MAIL_DIRECTION_OUTBOUND", Value: 7}, {Key: "MAIL_DIRECTION_INBOUND", Value: 2}},
		Total: 12,
	}}
	svc := newTestService(t, queryer, nil)

	result, err := svc.Breakdown(context.Background(), workspace, MetricInput{
		Start: start, End: start.Add(time.Hour), Metric: "egress_tasks", Dimension: "direction", Limit: 10,
	})
	require.NoError(t, err)
	assert.EqualValues(t, 12, result.Total)
	assert.EqualValues(t, 3, result.Other)
	require.Len(t, result.Items, 2)
	assert.Equal(t, "DIRECTION OUTBOUND", result.Items[0].DisplayName)
	assert.Equal(t, ResourceNotApplicable, result.Items[0].ResourceState)
	assert.Equal(t, 10, queryer.breakdownQuery.Limit)
}

func TestBreakdownNamesListenersAndRejectsIncompatiblePairs(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	listenerID := uuid.New()
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{breakdown: BreakdownResult{
		Items: []BreakdownValue{{Key: listenerID.String(), Value: 1}}, Total: 1,
	}}
	svc := newTestService(t, queryer, &fakeListeners{listeners: []db.Listener{{ID: listenerID, TenantID: workspace.ID, DisplayName: "inbound"}}})

	result, err := svc.Breakdown(context.Background(), workspace, MetricInput{
		Start: start, End: start.Add(time.Hour), Metric: "egress_tasks", Dimension: "listener", Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, result.Items, 1)
	assert.Equal(t, "inbound", result.Items[0].DisplayName)
	assert.Equal(t, ResourceCurrent, result.Items[0].ResourceState)

	queryer.breakdown = BreakdownResult{}
	_, err = svc.Breakdown(context.Background(), workspace, MetricInput{
		Start: start, End: start.Add(time.Hour), Metric: "egress_tasks", Dimension: "smtp_status_code", Limit: 10,
	})
	require.ErrorIs(t, err, ErrInvalidBreakdown)
}

func TestBreakdownRejectsARankingThatExceedsItsTotal(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{breakdown: BreakdownResult{
		Items: []BreakdownValue{{Key: "a", Value: 5}, {Key: "b", Value: 5}}, Total: 9,
	}}
	svc := newTestService(t, queryer, nil)

	_, err := svc.Breakdown(context.Background(), workspace, MetricInput{
		Start: start, End: start.Add(time.Hour), Metric: "egress_tasks", Dimension: "direction", Limit: 10,
	})
	require.ErrorIs(t, err, ErrRepresentation)
}

func TestSeriesSortsKeysAndZeroFillsEveryBucket(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{series: []SeriesValue{
		{Start: start.Add(time.Hour), Key: "b", Value: 2},
		{Start: start, Key: "other", Value: 1},
		{Start: start, Key: "a", Value: 3},
	}}
	svc := newTestService(t, queryer, nil)

	result, err := svc.Series(context.Background(), workspace, MetricInput{
		Start: start, End: start.Add(2 * time.Hour), Metric: "egress_tasks", Dimension: "direction", Limit: 2,
	})
	require.NoError(t, err)
	require.Len(t, result.Items, 3)
	assert.Equal(t, "a", result.Items[0].Key)
	assert.Equal(t, "other", result.Items[2].Key)
	require.Len(t, result.Items[0].Points, 2)
	assert.EqualValues(t, 3, result.Items[0].Points[0].Value)
	assert.EqualValues(t, 0, result.Items[0].Points[1].Value)
	assert.EqualValues(t, 1, result.Items[2].Points[0].Value)

	_, err = svc.Series(context.Background(), workspace, MetricInput{
		Start: start, End: start.Add(time.Hour), Metric: "application_statuses", Dimension: "smtp_status_code", Limit: 2,
	})
	require.ErrorIs(t, err, ErrInvalidSeries)
}

func TestDomainLifecycleNormalizesTheSelectedDomain(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{domain: DomainLifecycleResult{
		TotalCreated: 5,
		Items:        []DomainLifecycleItem{{RecipientDomain: "example.com", Created: 3, Succeeded: 2, Terminal: 2}},
	}}
	svc := newTestService(t, queryer, nil)

	result, err := svc.DomainLifecycle(context.Background(), workspace, DomainInput{
		Start: start, End: start.Add(time.Hour), ObservationEnd: start.Add(2 * time.Hour),
		RecipientDomain: "Example.COM.", HasRecipientDomain: true, Limit: 10,
	})
	require.NoError(t, err)
	assert.Equal(t, "example.com", queryer.domainQuery.RecipientDomain)
	assert.EqualValues(t, 2, result.OtherCreatedTasks)
	assert.EqualValues(t, 5, result.TotalCreatedTasks)

	_, err = svc.DomainLifecycle(context.Background(), workspace, DomainInput{
		Start: start, End: start.Add(time.Hour), ObservationEnd: start.Add(2 * time.Hour),
		RecipientDomain: "", HasRecipientDomain: true, Limit: 10,
	})
	require.ErrorIs(t, err, ErrInvalidRecipientDomain)
}

func TestLifecycleZeroFillsTheCohortBuckets(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	queryer := &fakeQueryer{lifecycle: LifecycleResult{
		CreatedTasks: 4, OriginEligibleTasks: 5, AttemptedTasks: 3, TerminalTasks: 2, MultiAttemptTasks: 1,
		TaskCount: 4, LogicalMessageCount: 2, TimeSeries: []LifecycleBucket{{Start: start.Add(time.Hour), Created: 4}},
	}}
	svc := newTestService(t, queryer, nil)

	result, err := svc.Lifecycle(context.Background(), workspace, LifecycleInput{
		Start: start, End: start.Add(2 * time.Hour), ObservationEnd: start.Add(3 * time.Hour),
	})
	require.NoError(t, err)
	require.Len(t, result.TimeSeries, 2)
	assert.EqualValues(t, 0, result.TimeSeries[0].Created)
	assert.EqualValues(t, 4, result.TimeSeries[1].Created)
	assert.EqualValues(t, 4, result.Cohort.CreatedTasks)
	assert.EqualValues(t, 2, result.MessageContent.LogicalMessageCount)
	assert.Equal(t, start.Add(3*time.Hour), result.ObservationEnd)
}

func TestLifecycleRejectsAnObservationBeforeTheCohortEnd(t *testing.T) {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	svc := newTestService(t, &fakeQueryer{}, nil)

	_, err := svc.Lifecycle(context.Background(), tenant.Tenant{ID: uuid.New()}, LifecycleInput{
		Start: start, End: start.Add(2 * time.Hour), ObservationEnd: start.Add(time.Hour),
	})
	require.ErrorIs(t, err, ErrInvalidInterval)
}
