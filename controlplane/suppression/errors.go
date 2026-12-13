// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package suppression

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The suppression resource's domain errors.
var (
	// ErrInvalidAddress is a path address that is not a mailbox.
	ErrInvalidAddress = errors.New("suppression: invalid email address")
	// ErrInvalidSearch is a list's q outside the contract's length bounds.
	ErrInvalidSearch = errors.New("suppression: invalid search query")
	// ErrNotFound is a tenant suppression the workspace does not have.
	ErrNotFound = errors.New("suppression: not found")
	// ErrGlobalNotFound is a global suppression that does not exist.
	ErrGlobalNotFound = errors.New("suppression: global not found")
	// ErrAlreadyExists is a tenant suppression for an address the workspace already suppresses,
	// whether it was added by a customer or by feedback.
	ErrAlreadyExists = errors.New("suppression: already exists")
	// ErrGlobalExists is a global suppression that already exists.
	ErrGlobalExists = errors.New("suppression: global already exists")
	// ErrSystemManaged is a change to a feedback-derived tenant suppression.
	ErrSystemManaged = errors.New("suppression: system managed")
	// ErrSystemManagedChanged is a manual change that lost a race with feedback, which made the row
	// system-managed after it was read.
	ErrSystemManagedChanged = errors.New("suppression: system managed after read")
	// ErrQuotaExceeded is a manual tenant suppression beyond the workspace's quota.
	ErrQuotaExceeded = errors.New("suppression: manual tenant suppression quota exceeded")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrInvalidAddress, Status: http.StatusBadRequest, Code: "invalid_request", Detail: "email_address is not a valid address"},
	{Err: ErrInvalidSearch, Status: http.StatusBadRequest, Code: "invalid_request", Detail: "q must be between 3 and 200 characters"},
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "suppression_not_found", Detail: "tenant suppression not found"},
	{Err: ErrGlobalNotFound, Status: http.StatusNotFound, Code: "global_suppression_not_found", Detail: "global suppression not found"},
	{Err: ErrAlreadyExists, Status: http.StatusConflict, Code: "suppression_already_exists", Detail: "suppression already exists for this tenant"},
	{Err: ErrGlobalExists, Status: http.StatusConflict, Code: "global_suppression_exists", Detail: "global suppression already exists"},
	{Err: ErrSystemManaged, Status: http.StatusConflict, Code: "suppression_system_managed", Detail: "feedback-derived suppressions cannot be modified manually"},
	{Err: ErrSystemManagedChanged, Status: http.StatusConflict, Code: "suppression_system_managed", Detail: "suppression state changed and is no longer manually mutable"},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "tenant_suppression_quota_exceeded", Detail: "the tenant suppression quota has been reached"},
}
