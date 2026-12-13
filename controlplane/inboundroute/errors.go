// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package inboundroute

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The inbound-route resource's domain errors.
var (
	// ErrNotFound is an inbound route the workspace does not have.
	ErrNotFound = errors.New("inboundroute: not found")
	// ErrAlreadyExists is a domain that already has an inbound route.
	ErrAlreadyExists = errors.New("inboundroute: domain already has an inbound route")
	// ErrListenerNotFound is a listener the workspace does not have.
	ErrListenerNotFound = errors.New("inboundroute: listener not found")
	// ErrNotMTAListener is a route pointing at a listener that does not receive inbound mail.
	ErrNotMTAListener = errors.New("inboundroute: mta_listener_id must reference an mta listener")
	// ErrDomainNotFound is a domain the workspace has not onboarded.
	ErrDomainNotFound = errors.New("inboundroute: domain is not onboarded for this tenant")
	// ErrDomainAlreadyClaimed is a domain another workspace has already onboarded.
	ErrDomainAlreadyClaimed = errors.New("inboundroute: domain is already claimed")
	// ErrDomainQuotaExceeded is an onboarding that would exceed the workspace's domain limit.
	ErrDomainQuotaExceeded = errors.New("inboundroute: domain quota exceeded")
	// ErrQuotaExceeded is a route that would exceed the workspace's inbound-route limit.
	ErrQuotaExceeded = errors.New("inboundroute: inbound-route quota exceeded")
	// ErrInvalidDomainFilter is a domain_name filter that is not a domain name. The list operation
	// declares 400 but not 422, so the filter's validation error maps to invalid_request.
	ErrInvalidDomainFilter = errors.New("inboundroute: domain_name must be a valid domain name")
	// ErrTokenFailed is a verification challenge the control plane could not draw.
	ErrTokenFailed = errors.New("inboundroute: could not create the verification challenge")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "inbound_route_not_found", Detail: "inbound route not found"},
	{Err: ErrAlreadyExists, Status: http.StatusConflict, Code: "inbound_route_already_exists", Detail: "domain already has an inbound route"},
	{Err: ErrListenerNotFound, Status: http.StatusNotFound, Code: "listener_not_found", Detail: "listener not found"},
	{Err: ErrNotMTAListener, Status: http.StatusUnprocessableEntity, Code: "validation_failed", Detail: "mta_listener_id must reference an mta listener"},
	{Err: ErrDomainNotFound, Status: http.StatusNotFound, Code: "domain_not_found", Detail: "domain is not onboarded for this tenant"},
	{Err: ErrDomainAlreadyClaimed, Status: http.StatusConflict, Code: "domain_already_claimed", Detail: "domain is already claimed"},
	{Err: ErrDomainQuotaExceeded, Status: http.StatusTooManyRequests, Code: "domain_quota_exceeded", Detail: "the tenant domain quota has been reached"},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "inbound_route_quota_exceeded", Detail: "the tenant inbound-route quota has been reached"},
	{Err: ErrInvalidDomainFilter, Status: http.StatusBadRequest, Code: "invalid_request", Detail: "domain_name must be a valid domain name"},
	{Err: ErrTokenFailed, Status: http.StatusInternalServerError, Code: "inbound_route_token_failed",
		Detail: "the control plane could not create the inbound verification challenge"},
}
