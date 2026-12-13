// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
)

// Handler answers the mail analytics operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler { return &Handler{svc: svc, errs: errs} }

// GetMailAnalyticsOverview returns the workspace's overview, time series, and listener ranking.
func (h *Handler) GetMailAnalyticsOverview(ctx context.Context, params gen.GetMailAnalyticsOverviewParams) (gen.GetMailAnalyticsOverviewRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsOverviewRes](ctx, h.errs, err), nil
	}
	result, err := h.svc.Overview(ctx, t, IntervalInput{Start: params.StartAt, End: params.EndAt})
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsOverviewRes](ctx, h.errs, err), nil
	}
	response, err := overviewToAPI(result)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsOverviewRes](ctx, h.errs, err), nil
	}
	return &gen.MailAnalyticsOverviewHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// GetMailAnalyticsBreakdown returns a bounded breakdown of one metric by one dimension.
func (h *Handler) GetMailAnalyticsBreakdown(ctx context.Context, params gen.GetMailAnalyticsBreakdownParams) (gen.GetMailAnalyticsBreakdownRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsBreakdownRes](ctx, h.errs, err), nil
	}
	result, err := h.svc.Breakdown(ctx, t, MetricInput{
		Start: params.StartAt, End: params.EndAt,
		Metric: string(params.Metric), Dimension: string(params.Dimension), Limit: int(params.Limit.Or(10)),
	})
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsBreakdownRes](ctx, h.errs, err), nil
	}
	return &gen.MailAnalyticsBreakdownHeaders{XTraceID: api.TraceID(ctx), Response: breakdownToAPI(result)}, nil
}

// GetMailAnalyticsComparison returns the requested interval beside the preceding one.
func (h *Handler) GetMailAnalyticsComparison(ctx context.Context, params gen.GetMailAnalyticsComparisonParams) (gen.GetMailAnalyticsComparisonRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsComparisonRes](ctx, h.errs, err), nil
	}
	result, err := h.svc.Comparison(ctx, t, IntervalInput{Start: params.StartAt, End: params.EndAt})
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsComparisonRes](ctx, h.errs, err), nil
	}
	response, err := comparisonToAPI(result)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsComparisonRes](ctx, h.errs, err), nil
	}
	return &gen.MailAnalyticsComparisonHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// GetMailAnalyticsActivityHeatmap returns the UTC weekday/hour task activity heatmap.
func (h *Handler) GetMailAnalyticsActivityHeatmap(ctx context.Context, params gen.GetMailAnalyticsActivityHeatmapParams) (gen.GetMailAnalyticsActivityHeatmapRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsActivityHeatmapRes](ctx, h.errs, err), nil
	}
	result, err := h.svc.ActivityHeatmap(ctx, t, IntervalInput{Start: params.StartAt, End: params.EndAt})
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsActivityHeatmapRes](ctx, h.errs, err), nil
	}
	return &gen.MailAnalyticsActivityHeatmapHeaders{XTraceID: api.TraceID(ctx), Response: heatmapToAPI(result)}, nil
}

// GetMailAnalyticsSeries returns zero-filled additive series for one metric and dimension.
func (h *Handler) GetMailAnalyticsSeries(ctx context.Context, params gen.GetMailAnalyticsSeriesParams) (gen.GetMailAnalyticsSeriesRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsSeriesRes](ctx, h.errs, err), nil
	}
	result, err := h.svc.Series(ctx, t, MetricInput{
		Start: params.StartAt, End: params.EndAt,
		Metric: string(params.Metric), Dimension: string(params.Dimension), Limit: int(params.Limit.Or(10)),
	})
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsSeriesRes](ctx, h.errs, err), nil
	}
	return &gen.MailAnalyticsSeriesHeaders{XTraceID: api.TraceID(ctx), Response: seriesToAPI(result)}, nil
}

// GetMailAnalyticsDomainLifecycle returns bounded recipient-domain lifecycle analytics.
func (h *Handler) GetMailAnalyticsDomainLifecycle(ctx context.Context, params gen.GetMailAnalyticsDomainLifecycleParams) (gen.GetMailAnalyticsDomainLifecycleRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsDomainLifecycleRes](ctx, h.errs, err), nil
	}
	recipientDomain, hasRecipientDomain := params.RecipientDomain.Get()
	result, err := h.svc.DomainLifecycle(ctx, t, DomainInput{
		Start: params.StartAt, End: params.EndAt, ObservationEnd: params.ObservationEndAt,
		RecipientDomain: recipientDomain, HasRecipientDomain: hasRecipientDomain, Limit: int(params.Limit.Or(10)),
	})
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsDomainLifecycleRes](ctx, h.errs, err), nil
	}
	response, err := domainLifecycleToAPI(result)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsDomainLifecycleRes](ctx, h.errs, err), nil
	}
	return &gen.MailAnalyticsDomainLifecycleHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// GetMailAnalyticsTaskSizeStatistics returns the task-created size distribution per bucket.
func (h *Handler) GetMailAnalyticsTaskSizeStatistics(ctx context.Context, params gen.GetMailAnalyticsTaskSizeStatisticsParams) (gen.GetMailAnalyticsTaskSizeStatisticsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsTaskSizeStatisticsRes](ctx, h.errs, err), nil
	}
	result, err := h.svc.TaskSizeStatistics(ctx, t, IntervalInput{Start: params.StartAt, End: params.EndAt})
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsTaskSizeStatisticsRes](ctx, h.errs, err), nil
	}
	return &gen.MailAnalyticsTaskSizeStatisticsHeaders{XTraceID: api.TraceID(ctx), Response: taskSizesToAPI(result)}, nil
}

// GetMailAnalyticsLifecycle returns the workspace's task-cohort lifecycle analytics.
func (h *Handler) GetMailAnalyticsLifecycle(ctx context.Context, params gen.GetMailAnalyticsLifecycleParams) (gen.GetMailAnalyticsLifecycleRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsLifecycleRes](ctx, h.errs, err), nil
	}
	result, err := h.svc.Lifecycle(ctx, t, LifecycleInput{
		Start: params.StartAt, End: params.EndAt, ObservationEnd: params.ObservationEndAt,
	})
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsLifecycleRes](ctx, h.errs, err), nil
	}
	response, err := lifecycleToAPI(result)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsLifecycleRes](ctx, h.errs, err), nil
	}
	return &gen.MailAnalyticsLifecycleHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}

// GetMailAnalyticsListenerOverview returns one listener's overview and time series.
func (h *Handler) GetMailAnalyticsListenerOverview(ctx context.Context, params gen.GetMailAnalyticsListenerOverviewParams) (gen.GetMailAnalyticsListenerOverviewRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsListenerOverviewRes](ctx, h.errs, err), nil
	}
	result, err := h.svc.ListenerOverview(ctx, t, ListenerInput{
		Start: params.StartAt, End: params.EndAt, ListenerID: params.ListenerID,
	})
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsListenerOverviewRes](ctx, h.errs, err), nil
	}
	response, err := listenerOverviewToAPI(result)
	if err != nil {
		return api.Fail[gen.GetMailAnalyticsListenerOverviewRes](ctx, h.errs, err), nil
	}
	return &gen.MailAnalyticsListenerOverviewHeaders{XTraceID: api.TraceID(ctx), Response: response}, nil
}
