// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"fmt"
	"strings"

	"corbie.sh/config"
)

// mailEventsTable is the ClickHouse mail ledger table every query reads.
const mailEventsTable = "mail_events"

// metricSelect is the fixed overview metric projection. A task counts when its task-created fact
// exists, terminal outcomes count unique task IDs after replacement finalization, SMTP classes count
// only SMTP-channel lifecycle facts with a non-zero status, and feedback counts only the feedback
// service's facts.
func metricSelect() string {
	return `    countIf(event_type = 'MAIL_EVENT_TYPE_MESSAGE_SUBMISSION_ACCEPTED') AS accepted_submission,
    countIf(event_type = 'MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED') AS accepted_mta,
    countIf(event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED') AS egress_tasks,
    sumIf(size_bytes, event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED') AS data_bytes,
    sumIf(usage_units, event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED') AS usage_units,
    uniqExactIf(task_id, event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED') AS succeeded,
    uniqExactIf(task_id, event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED') AS failed,
    uniqExactIf(task_id, event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED') AS expired,
    uniqExactIf(task_id, event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED') AS suppressed,
    countIf(
        event_type IN (
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_ATTEMPTED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_DEFERRED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED'
        )
        AND delivery_channel = 'MAIL_DELIVERY_CHANNEL_SMTP'
        AND smtp_status_code >= 200 AND smtp_status_code < 300
    ) AS smtp_successful,
    countIf(
        event_type IN (
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_ATTEMPTED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_DEFERRED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED'
        )
        AND delivery_channel = 'MAIL_DELIVERY_CHANNEL_SMTP'
        AND smtp_status_code >= 400 AND smtp_status_code < 500
    ) AS smtp_temporary,
    countIf(
        event_type IN (
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_ATTEMPTED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_DEFERRED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED',
            'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED'
        )
        AND delivery_channel = 'MAIL_DELIVERY_CHANNEL_SMTP'
        AND smtp_status_code >= 500 AND smtp_status_code < 600
    ) AS smtp_permanent,
    countIf(source_service = 'smtp-feedback' AND event_type = 'MAIL_EVENT_TYPE_FEEDBACK_DSN_RECEIVED') AS feedback_dsn,
    countIf(source_service = 'smtp-feedback' AND event_type = 'MAIL_EVENT_TYPE_FEEDBACK_ARF_RECEIVED') AS feedback_arf,
    countIf(source_service = 'smtp-feedback' AND event_type = 'MAIL_EVENT_TYPE_FEEDBACK_ONE_CLICK_UNSUBSCRIBE_RECEIVED') AS feedback_unsubscribe,
    countIf(source_service = 'smtp-feedback' AND event_type = 'MAIL_EVENT_TYPE_FEEDBACK_TENANT_TRAINING_RECEIVED') AS feedback_training,
    countIf(event_type = 'MAIL_EVENT_TYPE_SUPPRESSION_APPLIED') AS suppressions_applied`
}

// bucketExpression returns the UTC calendar bucket for a granularity.
func bucketExpression(granularity Granularity) (string, error) {
	switch granularity {
	case GranularityHour:
		return "toStartOfHour(occurred_at)", nil
	case GranularityDay:
		return "toStartOfDay(occurred_at)", nil
	default:
		return "", fmt.Errorf("unsupported mail analytics granularity %q", granularity)
	}
}

// timeSeriesSQL projects the overview metrics into UTC calendar buckets.
func timeSeriesSQL(database string, granularity Granularity) (string, error) {
	bucket, err := bucketExpression(granularity)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`SELECT
    %s AS bucket_start,
%s
FROM %s.%s FINAL
WHERE tenant_id = ? AND occurred_at >= ? AND occurred_at < ?
GROUP BY bucket_start
ORDER BY bucket_start`,
		bucket, metricSelect(), quoteIdent(database), quoteIdent(mailEventsTable)), nil
}

// listenerOverviewSQL projects the overview metrics into buckets for one listener. listener_id is
// not part of the table's ordering key, so the predicate is evaluated after the tenant slice is
// read.
func listenerOverviewSQL(database string, granularity Granularity) (string, error) {
	bucket, err := bucketExpression(granularity)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`SELECT
    %s AS bucket_start,
%s
FROM %s.%s FINAL
WHERE tenant_id = ? AND occurred_at >= ? AND occurred_at < ? AND listener_id = ?
GROUP BY bucket_start
ORDER BY bucket_start`,
		bucket, metricSelect(), quoteIdent(database), quoteIdent(mailEventsTable)), nil
}

// listenerBreakdownSQL ranks listeners by created egress tasks, deterministically by descending
// tasks and ascending listener ID, with the tenant's complete total beside the page. The ID is
// selected as text: the driver scans a UUID column only into its own UUID types.
func listenerBreakdownSQL(database string) string {
	return fmt.Sprintf(`SELECT
    toString(listener_id),
    count() AS egress_tasks,
    sum(count()) OVER () AS total_egress_tasks
FROM %s.%s FINAL
WHERE tenant_id = ?
  AND occurred_at >= ?
  AND occurred_at < ?
  AND event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED'
GROUP BY listener_id
ORDER BY egress_tasks DESC, listener_id ASC
LIMIT ?`, quoteIdent(database), quoteIdent(mailEventsTable))
}

// quoteIdent quotes one ClickHouse identifier, defaulting to the configured database.
func quoteIdent(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		value = config.DefaultClickHouseDatabase
	}
	return "`" + strings.ReplaceAll(value, "`", "``") + "`"
}
