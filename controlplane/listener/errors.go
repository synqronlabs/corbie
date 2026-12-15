// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package listener

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The listener resource's domain errors.
var (
	// ErrNotFound is a listener the workspace does not have.
	ErrNotFound = errors.New("listener: not found")
	// ErrRspamdNotMTA is a Rspamd scanning change to a listener that is not for inbound mail.
	ErrRspamdNotMTA = errors.New("listener: rspamd scanning is only valid for mta listeners")
	// ErrNotificationsUnavailable is a notification setting change with no consumer manager wired.
	ErrNotificationsUnavailable = errors.New("listener: notification consumers are not configured")
	// ErrQuotaExceeded is a workspace that has reached its listener limit.
	ErrQuotaExceeded = errors.New("listener: listener quota exceeded")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "listener_not_found", Detail: "listener not found"},
	{Err: ErrRspamdNotMTA, Status: http.StatusUnprocessableEntity, Code: "validation_failed", Detail: ErrRspamdNotMTA.Error()},
	{Err: ErrNotificationsUnavailable, Status: http.StatusInternalServerError, Code: "notifications_unavailable", Detail: "notification consumers are not configured"},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "listener_quota_exceeded", Detail: "the workspace listener quota has been reached"},
}
