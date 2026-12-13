// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import "fmt"

// taskSizeStatisticsSQL reports the task-created message-size distribution per UTC bucket. The
// percentiles are approximate: t-digest keeps the query's memory bounded over a long interval.
func taskSizeStatisticsSQL(database string, granularity Granularity) (string, error) {
	bucket, err := bucketExpression(granularity)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`SELECT %s AS bucket_start, count(), avg(size_bytes), quantilesTDigest(0.5, 0.9, 0.95, 0.99)(size_bytes)
FROM %s.%s FINAL
WHERE tenant_id = ? AND occurred_at >= ? AND occurred_at < ? AND event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED'
GROUP BY bucket_start ORDER BY bucket_start`,
		bucket, quoteIdent(database), quoteIdent(mailEventsTable)), nil
}
