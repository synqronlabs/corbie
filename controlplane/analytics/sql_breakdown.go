// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"fmt"
	"strings"
)

// dimension is one allow-listed grouping expression and the metric family it can group.
type dimension struct {
	expression string
	family     string
}

// metric is one allow-listed aggregate and the predicate that selects its facts. families are the
// dimension families the metric can be grouped by, so an incompatible pair never reaches SQL.
type metric struct {
	aggregate string
	predicate string
	families  map[string]bool
}

// The metric families a dimension belongs to.
const (
	familyGeneral     = "general"
	familyUsage       = "usage"
	familyOutcome     = "outcome"
	familySMTP        = "smtp"
	familyApplication = "application"
	familyFeedback    = "feedback"
	familySuppression = "suppression"
	familyForwarding  = "forwarding"
	familyTask        = "task"
)

// dimensions is the contract's dimension allow-list. Every expression is fixed here: a request
// value is never interpolated into SQL.
var dimensions = map[string]dimension{
	"none":                       {expression: "'total'", family: familyGeneral},
	"listener":                   {expression: "toString(listener_id)", family: familyGeneral},
	"direction":                  {expression: "direction", family: familyGeneral},
	"stream":                     {expression: "stream_type", family: familyGeneral},
	"channel":                    {expression: "delivery_channel", family: familyGeneral},
	"usage_metric":               {expression: "usage_metric", family: familyUsage},
	"outcome":                    {expression: "event_type", family: familyOutcome},
	"smtp_response_class":        {expression: "toString(intDiv(smtp_status_code, 100)) || 'xx'", family: familySMTP},
	"smtp_status_code":           {expression: "toString(smtp_status_code)", family: familySMTP},
	"enhanced_status_code":       {expression: "enhanced_status_code", family: familySMTP},
	"application_status_code":    {expression: "delivery_channel || ':' || toString(status_code)", family: familyApplication},
	"sender_domain":              {expression: "sender_domain", family: familyGeneral},
	"recipient_domain":           {expression: "recipient_domain", family: familyGeneral},
	"feedback_type":              {expression: "event_type", family: familyFeedback},
	"suppression_reason":         {expression: "suppression_reason", family: familySuppression},
	"suppression_scope":          {expression: "suppression_scope", family: familySuppression},
	"suppression_feedback_count": {expression: "toString(suppression_feedback_count)", family: familySuppression},
	"forwarding_outcome":         {expression: "event_type", family: familyForwarding},
	"forwarding_signal":          {expression: "feedback_signal_type", family: familyForwarding},
	"task_size": {expression: "multiIf(size_bytes < 10240, 'under_10_kib', size_bytes < 102400, 'from_10_to_100_kib', " +
		"size_bytes < 1048576, 'from_100_kib_to_1_mib', size_bytes < 5242880, 'from_1_to_5_mib', " +
		"size_bytes < 10485760, 'from_5_to_10_mib', size_bytes < 26214400, 'from_10_to_25_mib', " +
		"size_bytes < 52428800, 'from_25_to_50_mib', 'over_50_mib')", family: familyTask},
}

// metrics is the contract's metric allow-list, each with the facts it aggregates and the dimension
// families it may be grouped by.
var metrics = map[string]metric{
	"egress_tasks":              {aggregate: "count()", predicate: "event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED'", families: families(familyGeneral, familyTask)},
	"data_bytes":                {aggregate: "sum(size_bytes)", predicate: "event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED'", families: families(familyGeneral, familyTask)},
	"usage_units":               {aggregate: "sum(usage_units)", predicate: "usage_units > 0 AND event_type = 'MAIL_EVENT_TYPE_EGRESS_TASK_CREATED'", families: families(familyGeneral, familyUsage)},
	"terminal_tasks":            {aggregate: "uniqExact(task_id)", predicate: terminalOutcomePredicate, families: families(familyGeneral, familyOutcome)},
	"succeeded_tasks":           {aggregate: "uniqExact(task_id)", predicate: "event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED'", families: families(familyGeneral)},
	"failed_tasks":              {aggregate: "uniqExact(task_id)", predicate: "event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED'", families: families(familyGeneral)},
	"expired_tasks":             {aggregate: "uniqExact(task_id)", predicate: "event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED'", families: families(familyGeneral)},
	"deferred_events":           {aggregate: "count()", predicate: "event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_DEFERRED'", families: families(familyGeneral, familySMTP)},
	"smtp_responses":            {aggregate: "count()", predicate: "delivery_channel = 'MAIL_DELIVERY_CHANNEL_SMTP' AND smtp_status_code >= 200 AND smtp_status_code < 600", families: families(familyGeneral, familySMTP)},
	"smtp_failure_tasks":        {aggregate: "uniqExact(task_id)", predicate: "delivery_channel = 'MAIL_DELIVERY_CHANNEL_SMTP' AND event_type IN ('MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED','MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED')", families: families(familySMTP)},
	"application_statuses":      {aggregate: "count()", predicate: "delivery_channel != 'MAIL_DELIVERY_CHANNEL_SMTP' AND status_code > 0", families: families(familyApplication)},
	"application_failure_tasks": {aggregate: "uniqExact(task_id)", predicate: "delivery_channel != 'MAIL_DELIVERY_CHANNEL_SMTP' AND event_type IN ('MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED','MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED')", families: families(familyApplication)},
	"feedback_events":           {aggregate: "count()", predicate: "source_service = 'smtp-feedback' AND event_type IN ('MAIL_EVENT_TYPE_FEEDBACK_DSN_RECEIVED','MAIL_EVENT_TYPE_FEEDBACK_ARF_RECEIVED','MAIL_EVENT_TYPE_FEEDBACK_ONE_CLICK_UNSUBSCRIBE_RECEIVED','MAIL_EVENT_TYPE_FEEDBACK_TENANT_TRAINING_RECEIVED')", families: families(familyGeneral, familyFeedback)},
	"suppressions_applied":      {aggregate: "count()", predicate: "event_type = 'MAIL_EVENT_TYPE_SUPPRESSION_APPLIED'", families: families(familyGeneral, familySuppression)},
	"suppressed_tasks":          {aggregate: "uniqExact(task_id)", predicate: "event_type = 'MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED'", families: families(familyGeneral, familySuppression)},
	"forwarding_events":         {aggregate: "count()", predicate: "event_type IN ('MAIL_EVENT_TYPE_FEEDBACK_DSN_RECEIVED','MAIL_EVENT_TYPE_FORWARDING_DSN_SUPPRESSED') AND source_service != 'smtp-feedback'", families: families(familyGeneral, familyForwarding)},
	"forwarding_suppressions":   {aggregate: "count()", predicate: "event_type = 'MAIL_EVENT_TYPE_FORWARDING_DSN_SUPPRESSED'", families: families(familyForwarding)},
}

// terminalOutcomePredicate selects the four terminal task outcomes.
const terminalOutcomePredicate = "event_type IN ('MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUCCEEDED','MAIL_EVENT_TYPE_EGRESS_DELIVERY_FAILED','MAIL_EVENT_TYPE_EGRESS_DELIVERY_EXPIRED','MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED')"

// families builds a metric's dimension-family allow-list.
func families(values ...string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	return set
}

// plan resolves one metric and dimension to its fixed SQL fragments. An unknown value, or a pair
// from incompatible families, is refused before any query runs.
func plan(metricName, dimensionName string) (dimension, metric, error) {
	dim, ok := dimensions[dimensionName]
	if !ok {
		return dimension{}, metric{}, fmt.Errorf("unsupported analytics breakdown dimension %q", dimensionName)
	}
	met, ok := metrics[metricName]
	if !ok {
		return dimension{}, metric{}, fmt.Errorf("unsupported analytics breakdown metric %q", metricName)
	}
	if !met.families[dim.family] {
		return dimension{}, metric{}, fmt.Errorf("analytics metric %q cannot be grouped by %q", metricName, dimensionName)
	}
	return dim, met, nil
}

// breakdownSQL ranks the dimension's values by metric, with the tenant's complete total beside the
// page. Zero and nil identifiers are never reported as a dimension value.
func breakdownSQL(database, metricName, dimensionName string) (string, error) {
	dim, met, err := plan(metricName, dimensionName)
	if err != nil {
		return "", err
	}
	table := quoteIdent(database) + "." + quoteIdent(mailEventsTable)
	return fmt.Sprintf(`SELECT key, value, sum(value) OVER () AS total FROM (
SELECT toString(%s) AS key, %s AS value FROM %s FINAL
WHERE tenant_id = ? AND occurred_at >= ? AND occurred_at < ? AND %s
GROUP BY key HAVING key != '' AND key != '00000000-0000-0000-0000-000000000000')
ORDER BY value DESC, key ASC LIMIT ?`, dim.expression, met.aggregate, table, met.predicate), nil
}

// seriesSQL ranks the dimension's values over the complete interval and groups everything past the
// caller's limit into "other", per UTC bucket.
func seriesSQL(database string, granularity Granularity, metricName, dimensionName string) (string, error) {
	dim, met, err := plan(metricName, dimensionName)
	if err != nil {
		return "", err
	}
	bucket, err := bucketExpression(granularity)
	if err != nil {
		return "", err
	}
	table := quoteIdent(database) + "." + quoteIdent(mailEventsTable)
	return fmt.Sprintf(`WITH grouped AS (
    SELECT %s AS bucket_start, toString(%s) AS key, %s AS value
    FROM %s FINAL
    WHERE tenant_id = ? AND occurred_at >= ? AND occurred_at < ? AND %s
    GROUP BY bucket_start, key
    HAVING key != '' AND key != '00000000-0000-0000-0000-000000000000'
), scored AS (
    SELECT bucket_start, key, value, sum(value) OVER (PARTITION BY key) AS key_total FROM grouped
), ranked AS (
    SELECT bucket_start, key, value, key_total, dense_rank() OVER (ORDER BY key_total DESC, key ASC) AS category_rank FROM scored
)
SELECT bucket_start, if(category_rank <= ?, key, 'other') AS series_key, sum(value)
FROM ranked GROUP BY bucket_start, series_key ORDER BY bucket_start, series_key`,
		bucket, dim.expression, met.aggregate, table, met.predicate), nil
}

// humanizeKey turns a ledger key into the label the API shows. A key with no ledger prefix is
// returned unchanged.
func humanizeKey(value string) string {
	return strings.NewReplacer("MAIL_EVENT_TYPE_", "", "MAIL_", "", "_", " ").Replace(value)
}
