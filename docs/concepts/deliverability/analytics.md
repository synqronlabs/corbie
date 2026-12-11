---
title: Mail Analytics
description: Query delivery metrics, time series, SMTP code breakdowns, activity heatmaps, and cohort lifecycles.
sidebar:
  order: 4
---

Every acceptance, delivery attempt, deferral, terminal outcome, bounce, complaint, and suppression in Corbie is recorded into a workspace-isolated **mail ledger** with 730-day retention, and exposed through nine purpose-built analytics endpoints under `/v1/tenants/{slug}/mail-analytics/*`.

```d2 title="From live mail events to actionable analytics"
direction: down

runtime: Runtime Services (Submission / MTA / Egress / Feedback)
ledger: Mail Ledger
api: Mail Analytics API

runtime -> ledger: Structured mail events
ledger -> api: Bounded workspace-scoped aggregations
```

## Which analytics endpoint should I use?

All analytics endpoints require the `audit.read` scope and zero-offset UTC timestamps. `start_at` is inclusive and `end_at` is exclusive. The overview, listener overview, breakdown, series, comparison, activity heatmap, and task-size endpoints accept windows of at most **31 days**. The lifecycle and domain-lifecycle endpoints instead require an additional `observation_end_at`, cap the task-origin cohort at **7 days**, and cap the observed horizon at **8 days** from `start_at`. Endpoints that return a time series use hourly buckets for windows up to 72 hours and daily buckets for longer windows; their buckets are zero-filled and exactly partition the interval.

| Endpoint | What it returns | Best for |
| --- | --- | --- |
| **`/mail-analytics/overview`** | Workspace summary totals, UTC time series, and per-listener breakdown in one call. | Top-level workspace dashboard home view. |
| **`/mail-analytics/listener-overview`** | Accepted message count, egress task count, delivery success rate, and SMTP response class breakdown (`2xx`, `4xx`, `5xx`) for one listener. | Monitoring a specific Submission or MTA listener. |
| **`/mail-analytics/breakdown`** | Top `limit` (1–20, default 10) + `"other"` breakdown of one additive `metric` by one compatible `dimension`. | Ranking top recipient domains, top SMTP status codes (`550`, `421`), or suppression reasons. |
| **`/mail-analytics/series`** | Bucketed time series of one `metric`, grouped by one `dimension` (`none` for a single series). | Plotting delivery volume, deferrals, or failures over time. |
| **`/mail-analytics/comparison`** | Current window totals vs. the immediately preceding equal-length interval. | Showing period-over-period deltas (e.g. last 7 days vs. prior 7 days). |
| **`/mail-analytics/activity-heatmap`** | 168 zero-filled ISO weekday × UTC hour cells (`Mon=1..Sun=7`, `hour=0..23`) for egress tasks created. | Visualizing peak egress-task creation hours across the week. |
| **`/mail-analytics/task-size-statistics`** | Average and approximate (t-digest) percentiles of task-created message bytes per UTC bucket. | Auditing attachment and payload size patterns. |
| **`/mail-analytics/lifecycle`** | Task cohort outcomes, retry counts, and time-to-delivery percentiles (`≤ 7-day` cohort). | Measuring first-attempt vs. multi-attempt delivery latency. |
| **`/mail-analytics/domain-lifecycle`** | Per-recipient-domain cohort delivery, retry rate, and latency (`≤ 7-day` cohort). | Spotting which destination providers (e.g. `gmail.com`, `outlook.com`) are deferring or throttling your mail. |

## Canonical rate definitions

Rates are computed from fixed task counts:

- **Delivery Success Rate** (overview, listener overview, domain lifecycle): `succeeded_tasks / (succeeded_tasks + failed_tasks + expired_tasks)`. Suppressed tasks are reported separately and excluded, because Corbie blocked them before attempting network delivery.
- **Retry Rate** (lifecycle): `multi_attempt_tasks / attempted_tasks`.
- **Retry Rate** (domain lifecycle): `retried_tasks / created_tasks`. This denominator counts every task in the cohort, including suppressed tasks that were never attempted.
- **Terminal Observed Rate** (domain lifecycle): `terminal_tasks / created_tasks`.

## Available metrics & dimensions

- **Metrics (`metric`):** `egress_tasks`, `data_bytes`, `usage_units`, `terminal_tasks`, `succeeded_tasks`, `failed_tasks`, `expired_tasks`, `deferred_events`, `smtp_responses`, `smtp_failure_tasks`, `application_statuses`, `application_failure_tasks`, `feedback_events`, `suppressions_applied`, `suppressed_tasks`, `forwarding_events`, `forwarding_suppressions`.
- **Dimensions (`dimension`):** `none`, `listener`, `direction`, `stream`, `channel`, `usage_metric`, `outcome`, `smtp_response_class`, `smtp_status_code`, `enhanced_status_code`, `application_status_code`, `sender_domain`, `recipient_domain`, `feedback_type`, `suppression_reason`, `suppression_scope`, `suppression_feedback_count`, `forwarding_outcome`, `forwarding_signal`, `task_size`.

## Example: Breakdown of egress tasks by recipient domain

```ts title="TypeScript (@corbie-js/admin)"
import {
  AdminClient,
  mailAnalyticsDimension,
  mailAnalyticsMetric,
} from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
  token: process.env.CORBIE_API_TOKEN!,
});

const breakdown = await admin.workspace("acme-prod").mailAnalytics().breakdown({
  metric: mailAnalyticsMetric.egressTasks,
  dimension: mailAnalyticsDimension.recipientDomain,
  startAt: "2026-10-10T00:00:00Z",
  endAt: "2026-10-17T00:00:00Z",
  limit: 10,
});
```

```go title="Go (corbie-go/admin)"
ws := client.Workspace("acme-prod")
limit := int32(10)
breakdown, err := ws.MailAnalytics.GetBreakdown(ctx, admin.GetMailAnalyticsBreakdownQuery{
    StartAt:   time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC),
    EndAt:     time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC),
    Metric:    admin.MailAnalyticsBreakdownMetricEgressTasks,
    Dimension: admin.MailAnalyticsBreakdownDimensionRecipientDomain,
    Limit:     &limit,
})
if err != nil {
    return err
}
log.Printf("%d total, %d other", breakdown.Total, breakdown.Other)
```

```java title="Java (sh.corbie:admin)"
AdminClient admin = new AdminClient("@@CONTROL_PLANE_BASE_URL@@", token);

MailAnalyticsBreakdown breakdown = admin.workspace("acme-prod").mailAnalytics()
        .getMailAnalyticsBreakdown(
                "2026-10-10T00:00:00Z",
                "2026-10-17T00:00:00Z",
                MailAnalyticsMetric.EGRESS_TASKS,
                MailAnalyticsDimension.RECIPIENT_DOMAIN,
                10);
System.out.println(breakdown.total() + " total, " + breakdown.other() + " other");
```

```sh title="curl"
curl -sS -G "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/mail-analytics/breakdown" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  --data-urlencode "start_at=2026-10-10T00:00:00Z" \
  --data-urlencode "end_at=2026-10-17T00:00:00Z" \
  --data-urlencode "metric=egress_tasks" \
  --data-urlencode "dimension=recipient_domain" \
  --data-urlencode "limit=10"
```
