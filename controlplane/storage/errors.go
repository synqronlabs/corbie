// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The storage resource's domain errors. The codes are mxRaven's.
var (
	// ErrNotFound is a storage integration the workspace does not have, by ID or by storage_ref.
	ErrNotFound = errors.New("storage: not found")
	// ErrAlreadyExists is a storage_ref the workspace already uses.
	ErrAlreadyExists = errors.New("storage: already exists")
	// ErrReferencedDeactivate is a deactivation of an integration a published script references.
	ErrReferencedDeactivate = errors.New("storage: referenced integration cannot be deactivated")
	// ErrReferencedDelete is a deletion of an integration a published script references.
	ErrReferencedDelete = errors.New("storage: referenced integration cannot be deleted")
	// ErrQuotaExceeded is a creation past the workspace's storage integration limit.
	ErrQuotaExceeded = errors.New("storage: storage integration quota exceeded")
)

// Errors is the resource's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "storage_integration_not_found", Detail: "storage integration not found"},
	{Err: ErrAlreadyExists, Status: http.StatusConflict, Code: "storage_integration_already_exists", Detail: "storage_ref already exists for this tenant"},
	{Err: ErrReferencedDeactivate, Status: http.StatusConflict, Code: "storage_integration_referenced", Detail: "referenced storage integrations cannot be deactivated"},
	{Err: ErrReferencedDelete, Status: http.StatusConflict, Code: "storage_integration_referenced", Detail: "referenced storage integrations cannot be deleted"},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "storage_integration_quota_exceeded", Detail: "the tenant storage integration quota has been reached"},
}
