// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The analytics resource's domain errors. A handler never chooses a status: every error below is in
// Errors, and api.Fail answers it with the problem the contract declares.
var (
	// ErrUnavailable is a control plane deployed without a ClickHouse analytics store.
	ErrUnavailable = errors.New("analytics: the mail analytics store is not configured")
	// ErrBusy is a query refused because every analytics query slot is already running.
	ErrBusy = errors.New("analytics: too many analytics queries are already running")
	// ErrQueryFailed is a ledger query that failed or exceeded its timeout.
	ErrQueryFailed = errors.New("analytics: the mail ledger could not be queried")
	// ErrRepresentation is a query result this build cannot represent as the contract's models,
	// such as a bucket outside the requested interval or a bucket repeated by the query.
	ErrRepresentation = errors.New("analytics: the query result could not be represented")
	// ErrInvalidBreakdown is a metric and dimension that are not a compatible allow-listed pair.
	ErrInvalidBreakdown = errors.New("analytics: unsupported breakdown metric and dimension")
	// ErrInvalidSeries is a metric and dimension a time series may not group.
	ErrInvalidSeries = errors.New("analytics: unsupported series metric and dimension")
	// ErrInvalidRecipientDomain is a recipient_domain filter that is not a public DNS name.
	ErrInvalidRecipientDomain = errors.New("analytics: invalid recipient domain")
	// ErrInvalidInterval is the common kind of every analytics interval validation failure.
	ErrInvalidInterval = errors.New("analytics: invalid analytics interval")
	// errInvalidLimit is a limit outside the contract's 1..20 bound. The generated server rejects
	// one before the handler, so this is a defensive check, not a caller-reachable path.
	errInvalidLimit = errors.New("analytics: limit must be between 1 and 20")

	// The interval failures name the exact rule that was broken. Each keeps the old problem code
	// and detail.
	errIntervalUTC        = intervalError("start_at and end_at must use UTC")
	errIntervalOrder      = intervalError("start_at must be before end_at")
	errIntervalTooLong    = intervalError("the analytics interval may not exceed 31 days")
	errIntervalHourAlign  = intervalError("start_at and end_at must align to UTC hour boundaries")
	errIntervalDayAlign   = intervalError("start_at and end_at must align to UTC day boundaries")
	errObservationUTC     = intervalError("observation_end_at must use UTC")
	errObservationBefore  = intervalError("lifecycle observation end must not precede the cohort end")
	errCohortTooLong      = intervalError("lifecycle cohort may not exceed 7 days")
	errObservationTooLong = intervalError("lifecycle observation horizon may not exceed 8 days")
)

// intervalError is one interval rule's failure, matching ErrInvalidInterval.
type intervalError string

func (e intervalError) Error() string { return string(e) }

func (e intervalError) Unwrap() error { return ErrInvalidInterval }

// intervalMapping is the contract's one interval problem for each rule.
func intervalMapping(err intervalError) api.Mapping {
	return api.Mapping{Err: err, Status: http.StatusBadRequest, Code: "invalid_analytics_interval", Detail: err.Error()}
}

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	intervalMapping(errIntervalUTC),
	intervalMapping(errIntervalOrder),
	intervalMapping(errIntervalTooLong),
	intervalMapping(errIntervalHourAlign),
	intervalMapping(errIntervalDayAlign),
	intervalMapping(errObservationUTC),
	intervalMapping(errObservationBefore),
	intervalMapping(errCohortTooLong),
	intervalMapping(errObservationTooLong),
	{Err: ErrInvalidBreakdown, Status: http.StatusBadRequest, Code: "invalid_analytics_breakdown", Detail: "the analytics metric and dimension combination is not supported"},
	{Err: ErrInvalidSeries, Status: http.StatusBadRequest, Code: "invalid_analytics_series", Detail: "the analytics metric and dimension combination is not supported"},
	{Err: ErrInvalidRecipientDomain, Status: http.StatusBadRequest, Code: "invalid_recipient_domain", Detail: "recipient_domain must be a valid public domain name"},
	{Err: errInvalidLimit, Status: http.StatusBadRequest, Code: "invalid_request", Detail: "limit must be between 1 and 20"},
	{Err: ErrBusy, Status: http.StatusTooManyRequests, Code: "mail_analytics_busy", Detail: ErrBusy.Error()},
	{Err: ErrUnavailable, Status: http.StatusServiceUnavailable, Code: "mail_analytics_unavailable", Detail: "mail analytics is not configured"},
	{Err: ErrQueryFailed, Status: http.StatusServiceUnavailable, Code: "mail_analytics_query_failed", Detail: "mail analytics could not be queried"},
	{Err: ErrRepresentation, Status: http.StatusInternalServerError, Code: "mail_analytics_response_failed", Detail: "mail analytics could not be represented"},
}
