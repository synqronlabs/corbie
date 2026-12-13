// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package audit

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The audit resource's domain errors. The list operations declare 400 but not 422, so a filter
// outside the contract is a malformed request, as it was in mxRaven.
var (
	// ErrInvalidQuery is a q outside the contract's length bounds once trimmed.
	ErrInvalidQuery = errors.New("audit: search query outside its bounds")
	// ErrInvalidFilter is an audit filter value outside the contract's allow-list or bounds.
	ErrInvalidFilter = errors.New("audit: filter value outside its bounds")
	// ErrInvalidTimeRange is a created_from that is not before created_to.
	ErrInvalidTimeRange = errors.New("audit: time range is empty or reversed")
	// ErrUnsupportedResourceType is a resource search naming a type this installation does not
	// search. The generated decoder refuses an unknown contract enum value first, so this guards a
	// direct Service call.
	ErrUnsupportedResourceType = errors.New("audit: unsupported resource type")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrInvalidQuery, Status: http.StatusBadRequest, Code: "invalid_request", Detail: "q must contain between 3 and 200 characters"},
	{Err: ErrInvalidFilter, Status: http.StatusBadRequest, Code: "invalid_request", Detail: "a filter is outside the contract's bounds"},
	{Err: ErrInvalidTimeRange, Status: http.StatusBadRequest, Code: "invalid_request", Detail: "created_from must be before created_to"},
	{Err: ErrUnsupportedResourceType, Status: http.StatusBadRequest, Code: "invalid_request", Detail: "types contains an unsupported resource type"},
}
