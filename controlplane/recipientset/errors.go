// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The recipient-set resource's domain errors.
var (
	// ErrNotFound is a recipient set the workspace does not have.
	ErrNotFound = errors.New("recipientset: not found")
	// ErrAlreadyExists is a set reference the workspace already uses.
	ErrAlreadyExists = errors.New("recipientset: recipient set already exists")
	// ErrReferenced is a deletion of a set a published routing script declares.
	ErrReferenced = errors.New("recipientset: referenced by a published routing script")
	// ErrMemberExists is an address the set already holds, on an add that must not pass silently.
	ErrMemberExists = errors.New("recipientset: recipient set member already exists")
	// ErrMemberNotFound is an address the set does not hold.
	ErrMemberNotFound = errors.New("recipientset: recipient set member not found")
	// ErrSetQuotaExceeded is a create that would exceed one of the workspace's recipient-set limits.
	ErrSetQuotaExceeded = errors.New("recipientset: recipient-set limit reached")
	// ErrMemberQuotaExceeded is an add that would exceed the workspace's or the set's member limit.
	ErrMemberQuotaExceeded = errors.New("recipientset: recipient-set member limit reached")
	// ErrInvalidAddedRange is a member list whose added_from is not before added_to.
	ErrInvalidAddedRange = errors.New("recipientset: added_from must be before added_to")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's, except
// recipient_set_referenced, which Corbie added with the guard on declared sets.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "recipient_set_not_found", Detail: "recipient set not found"},
	{Err: ErrAlreadyExists, Status: http.StatusConflict, Code: "recipient_set_already_exists", Detail: "recipient set already exists for this workspace"},
	{Err: ErrReferenced, Status: http.StatusConflict, Code: "recipient_set_referenced", Detail: "referenced recipient sets cannot be deleted"},
	{Err: ErrMemberExists, Status: http.StatusConflict, Code: "recipient_set_member_already_exists", Detail: "recipient set member already exists"},
	{Err: ErrMemberNotFound, Status: http.StatusNotFound, Code: "recipient_set_member_not_found", Detail: "recipient set member not found"},
	{Err: ErrSetQuotaExceeded, Status: http.StatusTooManyRequests, Code: "recipient_set_quota_exceeded", Detail: "the workspace recipient-set quota has been reached"},
	{Err: ErrMemberQuotaExceeded, Status: http.StatusTooManyRequests, Code: "recipient_set_member_quota_exceeded", Detail: "the workspace recipient-set member quota has been reached"},
	{Err: ErrInvalidAddedRange, Status: http.StatusBadRequest, Code: "invalid_request", Detail: "added_from must be before added_to"},
}
