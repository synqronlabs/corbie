// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package listener

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/api"
)

// constraintWebhookUnavailable is raised by validate_listener_notification_webhook when the
// webhook endpoint a listener names is missing or inactive.
const constraintWebhookUnavailable = "listener_notification_webhook_unavailable"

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
	// ErrWebhookUnavailable is a notification webhook endpoint the workspace does not have or has
	// deactivated.
	ErrWebhookUnavailable = errors.New("listener: webhook endpoint is not an active endpoint of this workspace")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "listener_not_found", Detail: "listener not found"},
	{Err: ErrRspamdNotMTA, Status: http.StatusUnprocessableEntity, Code: "validation_failed", Detail: ErrRspamdNotMTA.Error()},
	{Err: ErrNotificationsUnavailable, Status: http.StatusInternalServerError, Code: "notifications_unavailable", Detail: "notification consumers are not configured"},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "listener_quota_exceeded", Detail: "the workspace listener quota has been reached"},
	{Err: ErrWebhookUnavailable, Status: http.StatusUnprocessableEntity, Code: "webhook_endpoint_unavailable", Detail: "webhook_endpoint_id must name an active webhook endpoint of this workspace"},
}

// isWebhookUnavailable reports the database's refusal of a missing or inactive webhook endpoint.
func isWebhookUnavailable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == constraintWebhookUnavailable
}
