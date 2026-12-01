package storage

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The storage resource's domain errors. The codes are mxRaven's.
var (
	// ErrNotFound is a storage integration the workspace does not have.
	ErrNotFound = errors.New("storage: not found")
	// ErrAlreadyExists is a storage_ref the workspace already uses.
	ErrAlreadyExists = errors.New("storage: storage_ref already exists")
	// ErrQuotaExceeded is a create past the workspace's effective limit for storage integrations.
	ErrQuotaExceeded = errors.New("storage: storage integration quota exceeded")
	// ErrReferencedWhenDeactivating is a deactivation a published routing script still references.
	ErrReferencedWhenDeactivating = errors.New("storage: referenced integration cannot be deactivated")
	// ErrReferencedWhenDeleting is a deletion a published routing script still references.
	ErrReferencedWhenDeleting = errors.New("storage: referenced integration cannot be deleted")
)

// Errors is the resource's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "storage_integration_not_found", Detail: "storage integration not found"},
	{Err: ErrAlreadyExists, Status: http.StatusConflict, Code: "storage_integration_already_exists", Detail: "storage_ref already exists for this tenant"},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "storage_integration_quota_exceeded", Detail: "the tenant storage integration quota has been reached"},
	{Err: ErrReferencedWhenDeactivating, Status: http.StatusConflict, Code: "storage_integration_referenced", Detail: "referenced storage integrations cannot be deactivated"},
	{Err: ErrReferencedWhenDeleting, Status: http.StatusConflict, Code: "storage_integration_referenced", Detail: "referenced storage integrations cannot be deleted"},
}
