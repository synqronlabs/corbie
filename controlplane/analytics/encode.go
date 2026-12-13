// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"uuid"

	"corbie.sh/controlplane/api/gen"
)

// consistencyNotice is the response's reminder that the ledger is eventually consistent.
const consistencyNotice = "Recently produced events may arrive later; queried_at is not a completeness watermark."

// metricsToAPI projects the fixed metric set onto the contract, deriving the accepted total and the
// delivery success rate.
func metricsToAPI(m Metrics) (gen.MailAnalyticsMetrics, error) {
	accepted, err := addCounts(m.AcceptedSubmission, m.AcceptedMTA)
	if err != nil {
		return gen.MailAnalyticsMetrics{}, err
	}
	terminal, err := addCounts(m.Succeeded, m.Failed, m.Expired)
	if err != nil {
		return gen.MailAnalyticsMetrics{}, err
	}
	return gen.MailAnalyticsMetrics{
		AcceptedMessages: gen.MailAnalyticsAcceptedMessages{
			Total: accepted, Submission: m.AcceptedSubmission, Mta: m.AcceptedMTA,
		},
		EgressTasks: m.EgressTasks, DataBytes: m.DataBytes, UsageUnits: m.UsageUnits,
		TerminalOutcomes: gen.MailAnalyticsTerminalOutcomes{
			Succeeded: m.Succeeded, Failed: m.Failed, Expired: m.Expired, Suppressed: m.Suppressed,
		},
		DeliverySuccessRate: rate(m.Succeeded, terminal),
		SMTPResponses: gen.MailAnalyticsSMTPResponses{
			Successful: m.SMTPSuccessful, TemporaryFailure: m.SMTPTemporary, PermanentFailure: m.SMTPPermanent,
		},
		Feedback: gen.MailAnalyticsFeedback{
			Dsn: m.FeedbackDSN, Arf: m.FeedbackARF, OneClickUnsubscribe: m.FeedbackUnsubscribe, TenantTraining: m.FeedbackTraining,
		},
		SuppressionsApplied: m.SuppressionsApplied,
	}, nil
}

// rate is a numerator, denominator, and the value the denominator implies; the value is null when
// there is nothing to divide.
func rate(numerator, denominator int64) gen.MailAnalyticsRate {
	return gen.MailAnalyticsRate{Numerator: numerator, Denominator: denominator, Value: optionalFloat(numerator, denominator)}
}

// ratio is a numerator, denominator, and the value the denominator implies.
func ratio(numerator, denominator int64) gen.MailAnalyticsRatio {
	return gen.MailAnalyticsRatio{Numerator: numerator, Denominator: denominator, Value: optionalFloat(numerator, denominator)}
}

// optionalFloat is numerator/denominator, or null when the denominator is zero.
func optionalFloat(numerator, denominator int64) gen.NilFloat64 {
	var value gen.NilFloat64
	value.SetToNull()
	if denominator > 0 {
		value.SetTo(float64(numerator) / float64(denominator))
	}
	return value
}

// latencyStatisticToAPI reports the percentiles as null when there were no samples.
func latencyStatisticToAPI(stat LatencyStatistic) gen.MailAnalyticsLatencyStatistic {
	values := [4]gen.NilFloat64{}
	for i := range values {
		values[i].SetToNull()
	}
	if stat.SampleCount > 0 {
		values[0].SetTo(stat.P50)
		values[1].SetTo(stat.P90)
		values[2].SetTo(stat.P95)
		values[3].SetTo(stat.P99)
	}
	return gen.MailAnalyticsLatencyStatistic{
		SampleCount: stat.SampleCount, P50Ms: values[0], P90Ms: values[1], P95Ms: values[2], P99Ms: values[3],
	}
}

// latencyMetricToAPI reports one latency statistic with its distribution.
func latencyMetricToAPI(metric LatencyMetric) (gen.MailAnalyticsLatencyMetric, error) {
	if len(metric.Distribution) > len(lifecycleBins) {
		return gen.MailAnalyticsLatencyMetric{}, representationError("the latency distribution exceeds its result limit")
	}
	stat := latencyStatisticToAPI(metric.Statistic)
	return gen.MailAnalyticsLatencyMetric{
		SampleCount: stat.SampleCount, P50Ms: stat.P50Ms, P90Ms: stat.P90Ms, P95Ms: stat.P95Ms, P99Ms: stat.P99Ms,
		Distribution: countBinsToAPI(metric.Distribution),
	}, nil
}

// countBinsToAPI labels each bounded distribution bucket.
func countBinsToAPI(bins []CountBin) []gen.MailAnalyticsCountBin {
	out := make([]gen.MailAnalyticsCountBin, len(bins))
	for i, bin := range bins {
		out[i] = gen.MailAnalyticsCountBin{Key: bin.Key, Label: binLabel(bin.Key), Count: bin.Count}
	}
	return out
}

// binLabel is the human label of a fixed distribution bucket.
func binLabel(key string) string {
	labels := map[string]string{
		"20_plus": "20+", "under_1s": "Under 1 second", "from_1_to_5s": "1–5 seconds", "from_5_to_30s": "5–30 seconds",
		"from_30s_to_2m": "30 seconds–2 minutes", "from_2_to_10m": "2–10 minutes", "from_10m_to_1h": "10 minutes–1 hour",
		"from_1_to_6h": "1–6 hours", "from_6_to_24h": "6–24 hours", "from_1_to_3d": "1–3 days", "from_3_to_7d": "3–7 days", "over_7d": "7+ days",
	}
	if label, ok := labels[key]; ok {
		return label
	}
	return key
}

// stdUUID converts the storage library's UUID to the contract's standard-library type.
func stdUUID(id uuid.UUID) uuid.UUID { return id }

// overviewToAPI encodes the tenant overview.
func overviewToAPI(result Overview) (gen.MailAnalyticsOverview, error) {
	summary, err := metricsToAPI(result.Summary)
	if err != nil {
		return gen.MailAnalyticsOverview{}, err
	}
	points := make([]gen.MailAnalyticsTimePoint, len(result.Buckets))
	for i, bucket := range result.Buckets {
		metrics, err := metricsToAPI(bucket.Metrics)
		if err != nil {
			return gen.MailAnalyticsOverview{}, err
		}
		points[i] = gen.MailAnalyticsTimePoint{BucketStart: bucket.Start, BucketEnd: bucket.End, Metrics: metrics}
	}
	granularity := gen.MailAnalyticsOverviewBucketGranularityHour
	if result.Interval.Granularity == GranularityDay {
		granularity = gen.MailAnalyticsOverviewBucketGranularityDay
	}
	return gen.MailAnalyticsOverview{
		StartAt: result.Interval.Start, EndAt: result.Interval.End, BucketGranularity: granularity,
		QueriedAt: result.QueriedAt, EventualConsistencyNotice: consistencyNotice,
		Summary: summary, TimeSeries: points, ListenerBreakdown: listenerBreakdownToAPI(result.Listeners),
	}, nil
}

// listenerBreakdownToAPI encodes the bounded listener ranking.
func listenerBreakdownToAPI(result ListenerBreakdown) gen.MailAnalyticsListenerBreakdown {
	items := make([]gen.MailAnalyticsListenerBreakdownItem, len(result.Items))
	for i, item := range result.Items {
		items[i] = gen.MailAnalyticsListenerBreakdownItem{
			ListenerID: stdUUID(item.ListenerID), DisplayName: item.DisplayName,
			ListenerState: listenerStateToAPI(item.State), EgressTasks: item.Tasks,
		}
	}
	return gen.MailAnalyticsListenerBreakdown{
		Limit: result.Limit, TotalEgressTasks: result.TotalTasks, Items: items, OtherEgressTasks: result.OtherTasks,
	}
}

// comparisonToAPI encodes both comparison periods.
func comparisonToAPI(result Comparison) (gen.MailAnalyticsComparison, error) {
	current, err := periodToAPI(result.Current)
	if err != nil {
		return gen.MailAnalyticsComparison{}, err
	}
	preceding, err := periodToAPI(result.Preceding)
	if err != nil {
		return gen.MailAnalyticsComparison{}, err
	}
	return gen.MailAnalyticsComparison{
		QueriedAt: result.QueriedAt, EventualConsistencyNotice: consistencyNotice,
		Current: current, Preceding: preceding,
	}, nil
}

func periodToAPI(period Period) (gen.MailAnalyticsComparisonPeriod, error) {
	metrics, err := metricsToAPI(period.Metrics)
	if err != nil {
		return gen.MailAnalyticsComparisonPeriod{}, err
	}
	return gen.MailAnalyticsComparisonPeriod{StartAt: period.Start, EndAt: period.End, Metrics: metrics}, nil
}

// breakdownToAPI encodes the bounded breakdown.
func breakdownToAPI(result Breakdown) gen.MailAnalyticsBreakdown {
	items := make([]gen.MailAnalyticsBreakdownItem, len(result.Items))
	for i, item := range result.Items {
		items[i] = gen.MailAnalyticsBreakdownItem{
			Key: item.Key, DisplayName: item.DisplayName,
			ResourceState: breakdownStateToAPI(item.ResourceState), Value: item.Value,
		}
	}
	return gen.MailAnalyticsBreakdown{
		StartAt: result.Interval.Start, EndAt: result.Interval.End, QueriedAt: result.QueriedAt,
		EventualConsistencyNotice: consistencyNotice,
		Metric:                    gen.MailAnalyticsBreakdownMetric(result.Metric), Dimension: gen.MailAnalyticsBreakdownDimension(result.Dimension),
		Limit: result.Limit, Total: result.Total, Items: items, Other: result.Other,
	}
}

// seriesToAPI encodes the bounded series.
func seriesToAPI(result Series) gen.MailAnalyticsSeries {
	items := make([]gen.MailAnalyticsSeriesItem, len(result.Items))
	for i, item := range result.Items {
		points := make([]gen.MailAnalyticsSeriesPoint, len(item.Points))
		for j, point := range item.Points {
			points[j] = gen.MailAnalyticsSeriesPoint{BucketStart: point.Start, BucketEnd: point.End, Value: point.Value}
		}
		items[i] = gen.MailAnalyticsSeriesItem{
			Key: item.Key, DisplayName: item.DisplayName,
			ResourceState: seriesStateToAPI(item.ResourceState), Points: points,
		}
	}
	granularity := gen.MailAnalyticsSeriesBucketGranularityHour
	if result.Interval.Granularity == GranularityDay {
		granularity = gen.MailAnalyticsSeriesBucketGranularityDay
	}
	return gen.MailAnalyticsSeries{
		StartAt: result.Interval.Start, EndAt: result.Interval.End, QueriedAt: result.QueriedAt,
		EventualConsistencyNotice: consistencyNotice, BucketGranularity: granularity,
		Metric: gen.MailAnalyticsBreakdownMetric(result.Metric), Dimension: gen.MailAnalyticsBreakdownDimension(result.Dimension),
		Limit: result.Limit, Series: items,
	}
}

// heatmapToAPI encodes the fixed 168-cell heatmap.
func heatmapToAPI(result Heatmap) gen.MailAnalyticsActivityHeatmap {
	cells := make([]gen.MailAnalyticsActivityHeatmapCell, len(result.Cells))
	for i, cell := range result.Cells {
		cells[i] = gen.MailAnalyticsActivityHeatmapCell{
			IsoWeekday: int32(cell.ISOWeekday),                    // #nosec G115 -- the weekday is validated to 1..7.
			Hour:       int32(cell.Hour), EgressTasks: cell.Tasks, // #nosec G115 -- the hour is validated to 0..23.
		}
	}
	return gen.MailAnalyticsActivityHeatmap{
		StartAt: result.Interval.Start, EndAt: result.Interval.End, QueriedAt: result.QueriedAt,
		EventualConsistencyNotice: consistencyNotice,
		Timezone:                  gen.MailAnalyticsActivityHeatmapTimezoneUTC, Metric: gen.MailAnalyticsActivityHeatmapMetricEgressTasks,
		Cells: cells,
	}
}

// taskSizesToAPI encodes the completed task-size buckets.
func taskSizesToAPI(result TaskSizes) gen.MailAnalyticsTaskSizeStatistics {
	buckets := make([]gen.MailAnalyticsTaskSizeBucket, len(result.Buckets))
	for i, bucket := range result.Buckets {
		buckets[i] = gen.MailAnalyticsTaskSizeBucket{
			BucketStart: bucket.Start, BucketEnd: bucket.Start.Add(result.Interval.Step),
			SampleCount: bucket.SampleCount, AverageBytes: bucket.Average,
			P50Bytes: bucket.P50, P90Bytes: bucket.P90, P95Bytes: bucket.P95, P99Bytes: bucket.P99,
		}
	}
	granularity := gen.MailAnalyticsTaskSizeStatisticsBucketGranularityHour
	if result.Interval.Granularity == GranularityDay {
		granularity = gen.MailAnalyticsTaskSizeStatisticsBucketGranularityDay
	}
	return gen.MailAnalyticsTaskSizeStatistics{
		StartAt: result.Interval.Start, EndAt: result.Interval.End, QueriedAt: result.QueriedAt,
		EventualConsistencyNotice: consistencyNotice, BucketGranularity: granularity, Buckets: buckets,
	}
}

// listenerStateToAPI encodes a listener's resource state.
func listenerStateToAPI(state ResourceState) gen.MailAnalyticsListenerBreakdownItemListenerState {
	if state == ResourceCurrent {
		return gen.MailAnalyticsListenerBreakdownItemListenerStateCurrent
	}
	return gen.MailAnalyticsListenerBreakdownItemListenerStateDeletedOrUnknown
}

// breakdownStateToAPI encodes a breakdown item's resource state.
func breakdownStateToAPI(state ResourceState) gen.MailAnalyticsBreakdownItemResourceState {
	switch state {
	case ResourceCurrent:
		return gen.MailAnalyticsBreakdownItemResourceStateCurrent
	case ResourceDeletedOrUnknown:
		return gen.MailAnalyticsBreakdownItemResourceStateDeletedOrUnknown
	default:
		return gen.MailAnalyticsBreakdownItemResourceStateNotApplicable
	}
}

// seriesStateToAPI encodes a series item's resource state.
func seriesStateToAPI(state ResourceState) gen.MailAnalyticsSeriesItemResourceState {
	switch state {
	case ResourceCurrent:
		return gen.MailAnalyticsSeriesItemResourceStateCurrent
	case ResourceDeletedOrUnknown:
		return gen.MailAnalyticsSeriesItemResourceStateDeletedOrUnknown
	default:
		return gen.MailAnalyticsSeriesItemResourceStateNotApplicable
	}
}
