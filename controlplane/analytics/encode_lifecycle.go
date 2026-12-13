// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import "corbie.sh/controlplane/api/gen"

// listenerOverviewToAPI encodes one listener's overview, which reports the accepted, task, delivery,
// and SMTP subset of the metric set.
func listenerOverviewToAPI(result ListenerOverview) (gen.MailAnalyticsListenerOverview, error) {
	summary, err := listenerMetricsToAPI(result.Summary)
	if err != nil {
		return gen.MailAnalyticsListenerOverview{}, err
	}
	points := make([]gen.MailAnalyticsListenerOverviewTimePoint, len(result.Buckets))
	for i, bucket := range result.Buckets {
		metrics, err := listenerMetricsToAPI(bucket.Metrics)
		if err != nil {
			return gen.MailAnalyticsListenerOverview{}, err
		}
		points[i] = gen.MailAnalyticsListenerOverviewTimePoint{
			BucketStart: bucket.Start, BucketEnd: bucket.End, Metrics: metrics,
		}
	}
	granularity := gen.MailAnalyticsListenerOverviewBucketGranularityHour
	if result.Interval.Granularity == GranularityDay {
		granularity = gen.MailAnalyticsListenerOverviewBucketGranularityDay
	}
	return gen.MailAnalyticsListenerOverview{
		StartAt: result.Interval.Start, EndAt: result.Interval.End, BucketGranularity: granularity,
		QueriedAt: result.QueriedAt, EventualConsistencyNotice: consistencyNotice,
		Listener: gen.MailAnalyticsListenerIdentity{
			ListenerID: stdUUID(result.Listener.ListenerID), DisplayName: result.Listener.DisplayName,
			ListenerState: identityStateToAPI(result.Listener.State),
		},
		Summary: summary, TimeSeries: points,
	}, nil
}

// listenerMetricsToAPI is the curated per-listener metric subset.
func listenerMetricsToAPI(m Metrics) (gen.MailAnalyticsListenerOverviewMetrics, error) {
	accepted, err := addCounts(m.AcceptedSubmission, m.AcceptedMTA)
	if err != nil {
		return gen.MailAnalyticsListenerOverviewMetrics{}, err
	}
	terminal, err := addCounts(m.Succeeded, m.Failed, m.Expired)
	if err != nil {
		return gen.MailAnalyticsListenerOverviewMetrics{}, err
	}
	return gen.MailAnalyticsListenerOverviewMetrics{
		AcceptedMessages: gen.MailAnalyticsAcceptedMessages{
			Total: accepted, Submission: m.AcceptedSubmission, Mta: m.AcceptedMTA,
		},
		EgressTasks: m.EgressTasks, DeliverySuccessRate: rate(m.Succeeded, terminal),
		SMTPResponses: gen.MailAnalyticsSMTPResponses{
			Successful: m.SMTPSuccessful, TemporaryFailure: m.SMTPTemporary, PermanentFailure: m.SMTPPermanent,
		},
	}, nil
}

// domainLifecycleToAPI encodes the bounded recipient-domain lifecycle analytics.
func domainLifecycleToAPI(result DomainLifecycle) (gen.MailAnalyticsDomainLifecycle, error) {
	items := make([]gen.MailAnalyticsDomainLifecycleItem, 0, len(result.Items))
	for _, item := range result.Items {
		deliveryTerminal, err := addCounts(item.Succeeded, item.Failed, item.Expired)
		if err != nil {
			return gen.MailAnalyticsDomainLifecycle{}, err
		}
		items = append(items, gen.MailAnalyticsDomainLifecycleItem{
			RecipientDomain: item.RecipientDomain, CreatedTasks: item.Created,
			SucceededTasks: item.Succeeded, FailedTasks: item.Failed, ExpiredTasks: item.Expired,
			SuppressedTasks:           item.Suppressed,
			DeliverySuccessRate:       rate(item.Succeeded, deliveryTerminal),
			RetryRate:                 rate(item.Retried, item.Created),
			TerminalObservedRate:      rate(item.Terminal, item.Created),
			SuccessfulDeliveryLatency: latencyStatisticToAPI(item.SuccessfulLatency),
		})
	}
	statuses := make([]gen.MailAnalyticsDomainFailureStatus, 0, len(result.FailureStatuses))
	for _, status := range result.FailureStatuses {
		channel := status.Channel
		if channel == "" {
			channel = "unknown"
		}
		statuses = append(statuses, gen.MailAnalyticsDomainFailureStatus{
			Channel: channel, SMTPStatusCode: int32(status.SMTPStatusCode),
			EnhancedStatusCode:    status.EnhancedStatusCode,
			ApplicationStatusCode: int64(status.ApplicationStatusCode), Count: status.Count,
		})
	}
	return gen.MailAnalyticsDomainLifecycle{
		StartAt: result.Start, EndAt: result.End, ObservationEndAt: result.ObservationEnd,
		QueriedAt: result.QueriedAt, EventualConsistencyNotice: consistencyNotice,
		Limit: result.Limit, TotalCreatedTasks: result.TotalCreatedTasks,
		OtherCreatedTasks: result.OtherCreatedTasks, Items: items, FailureStatuses: statuses,
	}, nil
}

// lifecycleToAPI encodes the task-cohort lifecycle analytics.
func lifecycleToAPI(result Lifecycle) (gen.MailAnalyticsLifecycle, error) {
	points := lifecycleTimeSeriesToAPI(result)
	latency, err := latencySetToAPI(result.Latency)
	if err != nil {
		return gen.MailAnalyticsLifecycle{}, err
	}
	sizes, err := latencyBySizeToAPI(result.LatencyBySize)
	if err != nil {
		return gen.MailAnalyticsLifecycle{}, err
	}
	granularity := gen.MailAnalyticsLifecycleBucketGranularityHour
	if result.Interval.Granularity == GranularityDay {
		granularity = gen.MailAnalyticsLifecycleBucketGranularityDay
	}
	return gen.MailAnalyticsLifecycle{
		StartAt: result.Interval.Start, EndAt: result.Interval.End, ObservationEndAt: result.ObservationEnd,
		BucketGranularity: granularity, QueriedAt: result.QueriedAt, EventualConsistencyNotice: consistencyNotice,
		Cohort: gen.MailAnalyticsLifecycleCohort{
			CreatedTasks: result.Cohort.CreatedTasks, OriginEligibleTasks: result.Cohort.OriginEligibleTasks,
			ObservationHours: result.ObservationEnd.Sub(result.Interval.Start).Hours(),
		},
		Funnel: gen.MailAnalyticsLifecycleFunnel{
			CreatedTasks: result.Funnel.CreatedTasks, AttemptedTasks: result.Funnel.AttemptedTasks,
			TerminalTasks: result.Funnel.TerminalTasks,
		},
		Retry: gen.MailAnalyticsRetry{
			AttemptedTasks: result.Retry.AttemptedTasks, MultiAttemptTasks: result.Retry.MultiAttemptTasks,
			Rate:                     rate(result.Retry.MultiAttemptTasks, result.Retry.AttemptedTasks),
			FinalAttemptDistribution: countBinsToAPI(result.Retry.Distribution),
		},
		Latency:    latency,
		TimeSeries: points, LatencyBySize: sizes,
		MessageContent: gen.MailAnalyticsMessageContent{
			TaskCount: result.MessageContent.TaskCount, LogicalMessageCount: result.MessageContent.LogicalMessageCount,
			TasksPerMessage:             ratio(result.MessageContent.TaskCount, result.MessageContent.LogicalMessageCount),
			RenderedContentTaskCount:    result.MessageContent.RenderedContentTaskCount,
			UniqueRenderedContentCount:  result.MessageContent.UniqueRenderedContent,
			TasksPerRenderedContent:     ratio(result.MessageContent.RenderedContentTaskCount, result.MessageContent.UniqueRenderedContent),
			TasksPerMessageDistribution: countBinsToAPI(result.MessageContent.TasksPerMessage),
		},
	}, nil
}

// lifecycleTimeSeriesToAPI encodes the completed cohort buckets.
func lifecycleTimeSeriesToAPI(result Lifecycle) []gen.MailAnalyticsLifecycleTimePoint {
	points := make([]gen.MailAnalyticsLifecycleTimePoint, len(result.TimeSeries))
	for i, bucket := range result.TimeSeries {
		points[i] = gen.MailAnalyticsLifecycleTimePoint{
			BucketStart: bucket.Start, BucketEnd: bucket.Start.Add(result.Interval.Step), CreatedTasks: bucket.Created,
			RetryRate:                 rate(bucket.MultiAttempt, bucket.Attempted),
			FirstAttemptLatency:       latencyStatisticToAPI(bucket.FirstAttempt),
			SuccessfulDeliveryLatency: latencyStatisticToAPI(bucket.Successful),
			TerminalOutcomeLatency:    latencyStatisticToAPI(bucket.TerminalOutcome),
		}
	}
	return points
}

// latencySetToAPI encodes the latency by stage and terminal outcome.
func latencySetToAPI(set LatencySet) (gen.MailAnalyticsLatencySet, error) {
	first, err := latencyMetricToAPI(set.FirstAttempt)
	if err != nil {
		return gen.MailAnalyticsLatencySet{}, err
	}
	successful, err := latencyMetricToAPI(set.SuccessfulDelivery)
	if err != nil {
		return gen.MailAnalyticsLatencySet{}, err
	}
	terminal, err := latencyMetricToAPI(set.TerminalOutcome)
	if err != nil {
		return gen.MailAnalyticsLatencySet{}, err
	}
	if len(set.TerminalByOutcome) > 4 {
		return gen.MailAnalyticsLatencySet{}, representationError("the terminal outcome latency exceeds its result limit")
	}
	byOutcome := make([]gen.MailAnalyticsOutcomeLatency, len(set.TerminalByOutcome))
	for i, group := range set.TerminalByOutcome {
		outcome, err := outcomeToAPI(group.Outcome)
		if err != nil {
			return gen.MailAnalyticsLatencySet{}, err
		}
		metric, err := latencyMetricToAPI(group.Metric)
		if err != nil {
			return gen.MailAnalyticsLatencySet{}, err
		}
		byOutcome[i] = gen.MailAnalyticsOutcomeLatency{Outcome: outcome, Latency: metric}
	}
	return gen.MailAnalyticsLatencySet{
		FirstAttempt: first, SuccessfulDelivery: successful, TerminalOutcome: terminal, TerminalByOutcome: byOutcome,
	}, nil
}

// latencyBySizeToAPI encodes terminal latency by message-size bin.
func latencyBySizeToAPI(groups []SizeLatency) ([]gen.MailAnalyticsLatencyBySize, error) {
	out := make([]gen.MailAnalyticsLatencyBySize, len(groups))
	for i, group := range groups {
		sizeBin, err := sizeBinToAPI(group.SizeBin)
		if err != nil {
			return nil, err
		}
		out[i] = gen.MailAnalyticsLatencyBySize{
			SizeBin: sizeBin, SampleCount: group.Statistic.SampleCount,
			TerminalOutcomeLatency: latencyStatisticToAPI(group.Statistic),
		}
	}
	return out, nil
}

// outcomeToAPI validates one terminal outcome key.
func outcomeToAPI(value string) (gen.MailAnalyticsOutcomeLatencyOutcome, error) {
	for _, outcome := range (gen.MailAnalyticsOutcomeLatencyOutcome("")).AllValues() {
		if string(outcome) == value {
			return outcome, nil
		}
	}
	return "", representationError("the analytics query returned an unknown terminal outcome")
}

// sizeBinToAPI validates one message-size bin key.
func sizeBinToAPI(value string) (gen.MailAnalyticsLatencyBySizeSizeBin, error) {
	for _, sizeBin := range (gen.MailAnalyticsLatencyBySizeSizeBin("")).AllValues() {
		if string(sizeBin) == value {
			return sizeBin, nil
		}
	}
	return "", representationError("the analytics query returned an unknown message-size bin")
}

// identityStateToAPI encodes a listener identity's resource state.
func identityStateToAPI(state ResourceState) gen.MailAnalyticsListenerIdentityListenerState {
	if state == ResourceCurrent {
		return gen.MailAnalyticsListenerIdentityListenerStateCurrent
	}
	return gen.MailAnalyticsListenerIdentityListenerStateDeletedOrUnknown
}
