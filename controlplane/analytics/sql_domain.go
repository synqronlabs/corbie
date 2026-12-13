// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import "fmt"

// domainLifecycleSQL groups the lifecycle cohort by the first envelope recipient domain recorded on
// the task-created fact: created tasks, each terminal outcome, retries, terminal coverage, and the
// successful-delivery latency of customer-action tasks, with the cohort's complete created total.
func domainLifecycleSQL(database string, selected bool) string {
	filter := ""
	if selected {
		filter = "AND recipient_domain = ?"
	}
	return lifecycleCTE(database) + fmt.Sprintf(`
SELECT
    recipient_domain,
    countIf(created) AS created_tasks,
    countIf(valid_success) AS succeeded_tasks,
    countIf(valid_failed) AS failed_tasks,
    countIf(valid_expired) AS expired_tasks,
    countIf(suppressed) AS suppressed_tasks,
    countIf(valid_first_attempt AND max_attempt > 1) AS retried_tasks,
    countIf(valid_terminal) AS terminal_tasks,
    countIf(task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_success) AS successful_samples,
    quantilesTDigestIf(0.5, 0.9, 0.95, 0.99)(successful_ms, task_class = 'MAIL_TASK_CLASS_CUSTOMER_ACTION' AND valid_success) AS successful_quantiles,
    sum(countIf(created)) OVER () AS total_created_tasks
FROM lifecycles
WHERE recipient_domain != '' %s
GROUP BY recipient_domain
ORDER BY created_tasks DESC, recipient_domain ASC
LIMIT ?`, filter)
}

// domainFailureStatusesSQL ranks the selected domain's terminal failure statuses.
func domainFailureStatusesSQL(database string) string {
	return lifecycleCTE(database) + `
SELECT failure_channel, failure_smtp_status_code, failure_enhanced_status_code, failure_application_status_code, count()
FROM lifecycles
WHERE recipient_domain = ? AND (valid_failed OR valid_expired)
GROUP BY failure_channel, failure_smtp_status_code, failure_enhanced_status_code, failure_application_status_code
ORDER BY count() DESC, failure_channel ASC, failure_smtp_status_code ASC, failure_enhanced_status_code ASC, failure_application_status_code ASC
LIMIT ?`
}
