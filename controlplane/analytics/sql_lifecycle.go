// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import "fmt"

// lifecycleCTE groups the tenant's ledger facts into one row per task, then derives the validity of
// each observed lifecycle step from the task's origin time. Legacy tasks without an origin time are
// excluded, and facts are read only inside the cohort and observation horizon.
func lifecycleCTE(database string) string {
	table := quoteIdent(database) + "." + quoteIdent(mailEventsTable)
	return fmt.Sprintf(`WITH task_facts AS (
    SELECT
        task_id,
        assumeNotNull(min(task_originated_at)) AS origin_at,
        countIf(event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED') > 0 AS created,
        countIf(event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_ATTEMPTED') > 0 AS attempted,
        countIf(event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED') > 0 AS successful,
        countIf(event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED') > 0 AS failed,
        countIf(event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED') > 0 AS expired,
        countIf(event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED') > 0 AS suppressed,
        countIf(event_type IN ('MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED')) > 0 AS terminal,
        minIf(occurred_at, event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_ATTEMPTED') AS first_attempt_at,
        minIf(occurred_at, event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED') AS successful_at,
        minIf(occurred_at, event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED') AS failed_at,
        minIf(occurred_at, event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED') AS expired_at,
        minIf(occurred_at, event_type IN ('MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED')) AS terminal_at,
        max(attempt) AS max_attempt,
        anyIf(task_class, event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED') AS task_class,
        anyIf(recipient_domain, event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED') AS recipient_domain,
        argMinIf(delivery_channel, occurred_at, event_type IN ('MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED')) AS failure_channel,
        argMinIf(smtp_status_code, occurred_at, event_type IN ('MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED')) AS failure_smtp_status_code,
        argMinIf(enhanced_status_code, occurred_at, event_type IN ('MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED')) AS failure_enhanced_status_code,
        argMinIf(status_code, occurred_at, event_type IN ('MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED')) AS failure_application_status_code,
        argMinIf(event_type, occurred_at, event_type IN ('MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED', 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED')) AS terminal_outcome,
        anyIf(size_bytes, event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED') AS size_bytes,
        anyIf(message_ref, event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED') AS message_ref,
        anyIf(rendered_eml_sha256, event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED') AS rendered_eml_sha256
    FROM %s FINAL
    WHERE tenant_id = ?
      AND task_originated_at >= ? AND task_originated_at < ?
      AND occurred_at >= ? AND occurred_at < ?
      AND task_id != toUUID('00000000-0000-0000-0000-000000000000')
    GROUP BY task_id
), lifecycles AS (
    SELECT task_id, origin_at, created, attempted, successful, failed, expired, suppressed,
        terminal, first_attempt_at, successful_at, failed_at, expired_at, terminal_at, max_attempt,
        task_class, recipient_domain, failure_channel, failure_smtp_status_code,
        failure_enhanced_status_code, failure_application_status_code, terminal_outcome,
        size_bytes, message_ref, rendered_eml_sha256,
        attempted AND first_attempt_at >= origin_at AS valid_first_attempt,
        successful AND successful_at >= origin_at AS valid_success,
        terminal AND terminal_at >= origin_at AS valid_terminal,
        failed AND failed_at >= origin_at AS valid_failed,
        expired AND expired_at >= origin_at AS valid_expired,
        dateDiff('millisecond', origin_at, first_attempt_at) AS first_attempt_ms,
        dateDiff('millisecond', origin_at, successful_at) AS successful_ms,
        dateDiff('millisecond', origin_at, terminal_at) AS terminal_ms
    FROM task_facts
)`, table)
}

// lifecycleSummarySQL is the cohort's funnel, content, and latency summary.
func lifecycleSummarySQL(database string) string {
	return lifecycleCTE(database) + `
SELECT
    countIf(created), count(), countIf(valid_first_attempt), countIf(valid_terminal), countIf(valid_success),
    countIf(valid_first_attempt AND max_attempt > 1),
    uniqExactIf(message_ref, created AND message_ref != ''),
    countIf(created AND length(rendered_eml_sha256) = 32),
    uniqExactIf(rendered_eml_sha256, created AND length(rendered_eml_sha256) = 32),
    countIf(task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_first_attempt),
    countIf(task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_success),
    countIf(task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_terminal),
    quantilesExactIf(0.5, 0.9, 0.95, 0.99)(first_attempt_ms, task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_first_attempt),
    quantilesExactIf(0.5, 0.9, 0.95, 0.99)(successful_ms, task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_success),
    quantilesExactIf(0.5, 0.9, 0.95, 0.99)(terminal_ms, task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_terminal)
FROM lifecycles`
}

// finalAttemptSQL is the bounded final-attempt distribution of terminal tasks.
func finalAttemptSQL(database string) string {
	return lifecycleCTE(database) + `
SELECT if(max_attempt >= 20, '20_plus', toString(max_attempt)) AS bin, count()
FROM lifecycles WHERE valid_terminal
GROUP BY bin ORDER BY if(bin = '20_plus', 20, toUInt64(bin))`
}

// tasksPerMessageSQL is the bounded tasks-per-logical-message distribution.
func tasksPerMessageSQL(database string) string {
	return lifecycleCTE(database) + `
SELECT if(tasks >= 20, '20_plus', toString(tasks)) AS bin, count()
FROM (SELECT message_ref, count() AS tasks FROM lifecycles WHERE created AND message_ref != '' GROUP BY message_ref)
GROUP BY bin ORDER BY if(bin = '20_plus', 20, toUInt64(bin))`
}

// latencyDistributionSQL is the customer-action latency distribution for each latency metric.
func latencyDistributionSQL(database string) string {
	return lifecycleCTE(database) + `
SELECT tupleElement(sample, 1) AS metric,
       multiIf(tupleElement(sample, 2) < 1000, 'under_1s', tupleElement(sample, 2) < 5000, 'from_1_to_5s', tupleElement(sample, 2) < 30000, 'from_5_to_30s', tupleElement(sample, 2) < 120000, 'from_30s_to_2m', tupleElement(sample, 2) < 600000, 'from_2_to_10m', tupleElement(sample, 2) < 3600000, 'from_10m_to_1h', tupleElement(sample, 2) < 21600000, 'from_1_to_6h', tupleElement(sample, 2) < 86400000, 'from_6_to_24h', tupleElement(sample, 2) < 259200000, 'from_1_to_3d', tupleElement(sample, 2) < 604800000, 'from_3_to_7d', 'over_7d') AS bin,
       count()
FROM lifecycles ARRAY JOIN [('first_attempt', first_attempt_ms, valid_first_attempt), ('successful_delivery', successful_ms, valid_success), ('terminal_outcome', terminal_ms, valid_terminal)] AS sample
WHERE task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND tupleElement(sample, 3)
GROUP BY metric, bin ORDER BY metric, min(tupleElement(sample, 2))`
}

// lifecycleTimeSeriesSQL is the cohort's per-bucket funnel and latency summary.
func lifecycleTimeSeriesSQL(database string, granularity Granularity) (string, error) {
	bucket := "toStartOfHour(origin_at)"
	if granularity == GranularityDay {
		bucket = "toStartOfDay(origin_at)"
	} else if granularity != GranularityHour {
		return "", fmt.Errorf("unsupported mail analytics granularity %q", granularity)
	}
	return lifecycleCTE(database) + fmt.Sprintf(`
SELECT %s AS bucket_start,
    countIf(created), countIf(valid_first_attempt), countIf(valid_first_attempt AND max_attempt > 1),
    countIf(task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_first_attempt),
    countIf(task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_success),
    countIf(task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_terminal),
    quantilesExactIf(0.5, 0.9, 0.95, 0.99)(first_attempt_ms, task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_first_attempt),
    quantilesExactIf(0.5, 0.9, 0.95, 0.99)(successful_ms, task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_success),
    quantilesExactIf(0.5, 0.9, 0.95, 0.99)(terminal_ms, task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_terminal)
FROM lifecycles GROUP BY bucket_start ORDER BY bucket_start`, bucket), nil
}

// sizeLatencySQL is terminal latency by fixed message-size bin.
func sizeLatencySQL(database string) string {
	return lifecycleCTE(database) + `
SELECT multiIf(size_bytes < 10240, 'under_10_kib', size_bytes < 102400, 'from_10_to_100_kib', size_bytes < 1048576, 'from_100_kib_to_1_mib', size_bytes < 5242880, 'from_1_to_5_mib', size_bytes < 10485760, 'from_5_to_10_mib', size_bytes < 26214400, 'from_10_to_25_mib', size_bytes < 52428800, 'from_25_to_50_mib', 'over_50_mib') AS size_bin,
       count(), quantilesExact(0.5, 0.9, 0.95, 0.99)(terminal_ms)
FROM lifecycles WHERE created AND task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_terminal
GROUP BY size_bin ORDER BY min(size_bytes)`
}

// outcomeLatencySQL is terminal latency by the four terminal outcomes, each with its distribution.
func outcomeLatencySQL(database string) string {
	return lifecycleCTE(database) + `
SELECT
    multiIf(terminal_outcome = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED', 'succeeded', terminal_outcome = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED', 'failed', terminal_outcome = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED', 'expired', 'suppressed') AS outcome,
    count(),
    quantilesExact(0.5, 0.9, 0.95, 0.99)(terminal_ms),
    [countIf(terminal_ms < 1000), countIf(terminal_ms >= 1000 AND terminal_ms < 5000), countIf(terminal_ms >= 5000 AND terminal_ms < 30000), countIf(terminal_ms >= 30000 AND terminal_ms < 120000), countIf(terminal_ms >= 120000 AND terminal_ms < 600000), countIf(terminal_ms >= 600000 AND terminal_ms < 3600000), countIf(terminal_ms >= 3600000 AND terminal_ms < 21600000), countIf(terminal_ms >= 21600000 AND terminal_ms < 86400000), countIf(terminal_ms >= 86400000 AND terminal_ms < 259200000), countIf(terminal_ms >= 259200000 AND terminal_ms < 604800000), countIf(terminal_ms >= 604800000)] AS distribution
FROM lifecycles
WHERE task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_terminal
GROUP BY outcome
ORDER BY indexOf(['succeeded', 'failed', 'expired', 'suppressed'], outcome)`
}

// lifecycleBins are the latency distribution's fixed bucket keys, in order.
var lifecycleBins = []string{
	"under_1s", "from_1_to_5s", "from_5_to_30s", "from_30s_to_2m", "from_2_to_10m",
	"from_10m_to_1h", "from_1_to_6h", "from_6_to_24h", "from_1_to_3d", "from_3_to_7d", "over_7d",
}
