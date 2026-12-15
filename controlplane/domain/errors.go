// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package domain

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The domain resource's domain errors.
var (
	// ErrNotFound is a domain the workspace does not have.
	ErrNotFound = errors.New("domain: not found")
	// ErrAlreadyClaimed is a domain name this or another workspace has already onboarded for sending.
	ErrAlreadyClaimed = errors.New("domain: already claimed")
	// ErrSendingNotEnabled is a sending change to a domain onboarded only for inbound mail.
	ErrSendingNotEnabled = errors.New("domain: not enabled for outbound sending")
	// ErrListenerNotFound is a listener the workspace does not have.
	ErrListenerNotFound = errors.New("domain: listener not found")
	// ErrNotSubmissionListener is a sending-domain policy on a listener that is not for submission.
	ErrNotSubmissionListener = errors.New("sending-domain-policy is only valid for submission listeners")
	// ErrQuotaExceeded is a workspace that has reached its domain limit.
	ErrQuotaExceeded = errors.New("domain: domain quota exceeded")
	// ErrDKIMRotationNotAllowed is a DKIM rotation of a domain that is not verified, is already
	// rotating, or rotated within the cool-down.
	ErrDKIMRotationNotAllowed = errors.New("domain: DKIM rotation not allowed now")
	// ErrSendingCleanupPending is switching sending on while the removal of the domain's records,
	// queued when it was switched off, has not run yet.
	ErrSendingCleanupPending = errors.New("domain: sending records are still being removed")
	// ErrDNSJobRunning is switching sending off while a job is publishing the domain's records.
	ErrDNSJobRunning = errors.New("domain: a DNS job for the domain is running")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "domain_not_found", Detail: "domain not found"},
	{Err: ErrAlreadyClaimed, Status: http.StatusConflict, Code: "domain_already_claimed", Detail: "domain is already claimed"},
	{Err: ErrSendingNotEnabled, Status: http.StatusConflict, Code: "sending_not_enabled", Detail: "domain is not enabled for outbound sending"},
	{Err: ErrListenerNotFound, Status: http.StatusNotFound, Code: "listener_not_found", Detail: "listener not found"},
	{Err: ErrNotSubmissionListener, Status: http.StatusUnprocessableEntity, Code: "listener_type_invalid", Detail: ErrNotSubmissionListener.Error()},
	{Err: ErrDKIMRotationNotAllowed, Status: http.StatusConflict, Code: "dkim_rotation_not_allowed", Detail: "a DKIM rotation needs a verified sending domain, no rotation in progress, and 7 days since the last one"},
	{Err: ErrSendingCleanupPending, Status: http.StatusConflict, Code: "sending_cleanup_pending", Detail: "the domain's sending records are still being removed; retry once the removal has run"},
	{Err: ErrDNSJobRunning, Status: http.StatusConflict, Code: "domain_dns_job_running", Detail: "DNS publishing or a DKIM rotation for the domain is running; retry once it finishes"},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "domain_quota_exceeded", Detail: "the workspace domain quota has been reached"},
}
