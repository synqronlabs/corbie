// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import "fmt"

// heatmapSQL counts the tenant's created egress tasks per ISO weekday and UTC hour. ClickHouse's
// toDayOfWeek is ISO-numbered, Monday 1 through Sunday 7.
func heatmapSQL(database string) string {
	return fmt.Sprintf(`SELECT toDayOfWeek(occurred_at) AS iso_weekday, toHour(occurred_at) AS utc_hour, count()
FROM %s.%s FINAL
WHERE tenant_id = ? AND occurred_at >= ? AND occurred_at < ?
  AND event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED'
GROUP BY iso_weekday, utc_hour ORDER BY iso_weekday, utc_hour`,
		quoteIdent(database), quoteIdent(mailEventsTable))
}
