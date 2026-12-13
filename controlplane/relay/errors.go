// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The relay resource's domain errors.
var (
	// ErrNotFound is a relay the workspace does not have.
	ErrNotFound = errors.New("relay: not found")
	// ErrAlreadyExists is a relay_ref this workspace already uses.
	ErrAlreadyExists = errors.New("relay: relay_ref already exists")
	// ErrQuotaExceeded is a create past the workspace's relay limit.
	ErrQuotaExceeded = errors.New("relay: the workspace SMTP relay quota has been reached")
	// ErrReferenced is a delete or deactivation of a relay a published routing script still names.
	ErrReferenced = errors.New("relay: referenced by a published routing script")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "smtp_relay_not_found", Detail: "SMTP relay not found"},
	{Err: ErrAlreadyExists, Status: http.StatusConflict, Code: "smtp_relay_already_exists", Detail: "relay_ref already exists for this workspace"},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "smtp_relay_quota_exceeded", Detail: "the workspace SMTP relay quota has been reached"},
	{Err: ErrReferenced, Status: http.StatusConflict, Code: "smtp_relay_referenced", Detail: "referenced SMTP relays cannot be deleted or deactivated"},
}
