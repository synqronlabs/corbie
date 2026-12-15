// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooksub

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The webhook subscription resource's domain errors.
var (
	// ErrListenerNotFound is a listener the workspace does not have.
	ErrListenerNotFound = errors.New("webhooksub: listener not found")
	// ErrNotFound is a subscription the listener does not have.
	ErrNotFound = errors.New("webhooksub: not found")
	// ErrEndpointUnavailable is an endpoint the workspace does not have, or has deactivated.
	ErrEndpointUnavailable = errors.New("webhooksub: webhook endpoint is not an active endpoint of this workspace")
	// ErrAlreadyExists is an endpoint the listener already has a subscription to.
	ErrAlreadyExists = errors.New("webhooksub: the listener already has a subscription to this endpoint")
	// ErrQuotaExceeded is a listener that has reached its subscription limit.
	ErrQuotaExceeded = errors.New("webhooksub: webhook subscription quota exceeded")
)

// Errors is the resource's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: ErrListenerNotFound, Status: http.StatusNotFound, Code: "listener_not_found", Detail: "listener not found"},
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "webhook_subscription_not_found", Detail: "webhook subscription not found"},
	{Err: ErrEndpointUnavailable, Status: http.StatusUnprocessableEntity, Code: "webhook_endpoint_unavailable", Detail: "webhook_endpoint_id is not an active webhook endpoint of this workspace"},
	{Err: ErrAlreadyExists, Status: http.StatusConflict, Code: "webhook_subscription_exists", Detail: "the listener already has a subscription to this webhook endpoint"},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "webhook_subscription_quota_exceeded", Detail: "the listener's webhook subscription quota has been reached"},
}
