// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api/gen"
)

func TestAnalyticsQueriesAreTenantScopedAndFinal(t *testing.T) {
	timeSeries, err := timeSeriesSQL("corbie", GranularityHour)
	require.NoError(t, err)
	listenerBreakdown := listenerBreakdownSQL("corbie")

	for _, query := range []string{timeSeries, listenerBreakdown} {
		upper := strings.ToUpper(query)
		assert.Contains(t, upper, "FROM `CORBIE`.`MAIL_EVENTS` FINAL")
		assert.Contains(t, query, "tenant_id = ?")
		assert.Contains(t, query, "occurred_at >= ?")
		assert.Contains(t, query, "occurred_at < ?")
	}
	assert.Contains(t, timeSeries, "source_service = 'smtp-feedback'")
	assert.Contains(t, timeSeries, "uniqExactIf(task_id")
	assert.Contains(t, listenerBreakdown, "ORDER BY egress_tasks DESC, listener_id ASC")
}

func TestTimeSeriesRejectsUnknownGranularity(t *testing.T) {
	_, err := timeSeriesSQL("corbie", "minute")
	require.ErrorContains(t, err, "unsupported mail analytics granularity")
}

func TestListenerOverviewQueryIsTenantScopedAndFinal(t *testing.T) {
	query, err := listenerOverviewSQL("corbie", GranularityDay)
	require.NoError(t, err)
	upper := strings.ToUpper(query)
	assert.Contains(t, upper, "FROM `CORBIE`.`MAIL_EVENTS` FINAL")
	assert.Contains(t, query, "tenant_id = ?")
	assert.Contains(t, query, "occurred_at >= ?")
	assert.Contains(t, query, "occurred_at < ?")
	assert.Contains(t, query, "listener_id = ?")

	_, err = listenerOverviewSQL("corbie", "minute")
	require.Error(t, err)
}

func TestBreakdownPlansAreAllowListed(t *testing.T) {
	tests := []struct{ metric, dimension string }{
		{"egress_tasks", "listener"}, {"data_bytes", "task_size"}, {"usage_units", "usage_metric"},
		{"terminal_tasks", "outcome"}, {"deferred_events", "enhanced_status_code"}, {"smtp_responses", "smtp_status_code"},
		{"smtp_failure_tasks", "enhanced_status_code"}, {"application_statuses", "application_status_code"},
		{"application_failure_tasks", "application_status_code"},
		{"feedback_events", "feedback_type"}, {"suppressions_applied", "suppression_reason"},
		{"suppressed_tasks", "suppression_scope"}, {"forwarding_events", "forwarding_outcome"}, {"forwarding_suppressions", "forwarding_signal"},
	}
	for _, tt := range tests {
		query, err := breakdownSQL("corbie", tt.metric, tt.dimension)
		require.NoError(t, err, "%s by %s", tt.metric, tt.dimension)
		assert.Contains(t, query, "tenant_id = ?")
		assert.Contains(t, query, " FINAL")
		_, _, err = plan(tt.metric, tt.dimension)
		require.NoError(t, err)
	}
	_, err := breakdownSQL("corbie", "egress_tasks", "smtp_status_code")
	require.Error(t, err)
	_, err = breakdownSQL("corbie", "drop table", "listener")
	require.Error(t, err)
	_, err = breakdownSQL("corbie", "application_statuses", "smtp_status_code")
	require.Error(t, err)
}

func TestAnalyticsPlanCoversTheContract(t *testing.T) {
	// Every contract metric and dimension must have a plan entry, or the API would answer 400 for a
	// value the contract declares.
	for _, metric := range (gen.MailAnalyticsBreakdownMetric("")).AllValues() {
		_, ok := metrics[string(metric)]
		assert.True(t, ok, "metric %q has no plan", metric)
	}
	for _, dimension := range (gen.MailAnalyticsBreakdownDimension("")).AllValues() {
		_, ok := dimensions[string(dimension)]
		assert.True(t, ok, "dimension %q has no plan", dimension)
	}
}

func TestUsageUnitsCountTasksOnly(t *testing.T) {
	assert.Contains(t, metricSelect(), "sumIf(usage_units, event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED') AS usage_units")
	query, err := breakdownSQL("corbie", "usage_units", "usage_metric")
	require.NoError(t, err)
	assert.Contains(t, query, "usage_units > 0 AND event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED'")
	assert.Contains(t, query, "usage_metric")
}

func TestOutcomeLatencyQueryIsBoundedAndTenantScoped(t *testing.T) {
	query := outcomeLatencySQL("corbie")
	assert.Contains(t, query, "tenant_id = ?")
	assert.Contains(t, query, " FINAL")
	assert.Contains(t, query, "GROUP BY outcome")
	assert.Contains(t, query, "MAIL_TASK_CLASS_CUSTOMER_ACTION")
}

func TestSeriesPlanIsBounded(t *testing.T) {
	query, err := seriesSQL("corbie", GranularityHour, "egress_tasks", "direction")
	require.NoError(t, err)
	assert.Contains(t, query, "dense_rank()")
	assert.Contains(t, query, "category_rank <= ?")
	assert.Contains(t, query, "tenant_id = ?")
	assert.Contains(t, query, " FINAL")
}

func TestTaskSizeStatisticsQueryIsTenantScoped(t *testing.T) {
	query, err := taskSizeStatisticsSQL("corbie", GranularityHour)
	require.NoError(t, err)
	assert.Contains(t, query, "tenant_id = ?")
	assert.Contains(t, query, " FINAL")
	assert.NotContains(t, query, "{tenant")
}

func TestHighCostQueriesRejectLongRanges(t *testing.T) {
	_, err := taskSizeStatisticsSQL("corbie", "minute")
	require.ErrorContains(t, err, "unsupported mail analytics granularity")
	_, err = lifecycleTimeSeriesSQL("corbie", "minute")
	require.ErrorContains(t, err, "unsupported mail analytics granularity")
}

func TestLifecycleQueriesAreTenantScopedAndBounded(t *testing.T) {
	for _, query := range []string{
		lifecycleSummarySQL("corbie"), finalAttemptSQL("corbie"), tasksPerMessageSQL("corbie"),
		latencyDistributionSQL("corbie"), sizeLatencySQL("corbie"), outcomeLatencySQL("corbie"),
		domainLifecycleSQL("corbie", false), domainFailureStatusesSQL("corbie"),
	} {
		assert.Contains(t, query, "tenant_id = ?")
		assert.Contains(t, query, " FINAL")
		assert.Contains(t, query, "task_originated_at >= ?")
	}
	selected := domainLifecycleSQL("corbie", true)
	assert.Contains(t, selected, "AND recipient_domain = ?")
	assert.NotContains(t, domainLifecycleSQL("corbie", false), "AND recipient_domain = ?")
}

func TestHeatmapQueryCountsTaskCreatedFacts(t *testing.T) {
	query := heatmapSQL("corbie")
	assert.Contains(t, query, "tenant_id = ?")
	assert.Contains(t, query, "event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED'")
	assert.Contains(t, query, "toDayOfWeek(occurred_at)")
	assert.Contains(t, query, "toHour(occurred_at)")
}

func TestHumanizeKeyDropsTheLedgerPrefix(t *testing.T) {
	assert.Equal(t, "EGRESS DELIVERY SUCCEEDED", humanizeKey("MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED"))
	assert.Equal(t, "DELIVERY CHANNEL SMTP", humanizeKey("MAIL_DELIVERY_CHANNEL_SMTP"))
	assert.Equal(t, "other", humanizeKey("other"))
}
