// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package member

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The member resource's domain errors.
var (
	// ErrNotFound is a user who is not a member of the workspace.
	ErrNotFound = errors.New("member: not found")
	// ErrOwnerOnly is a change to an owner, or a change that makes an owner, by someone who is not
	// an owner.
	ErrOwnerOnly = errors.New("member: only an owner can change an owner")
	// ErrLastOwner is a change that would leave the workspace without an owner.
	ErrLastOwner = errors.New("member: the workspace must keep an owner")
)

// Errors is the resource's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "member_not_found", Detail: "member not found"},
	{Err: ErrOwnerOnly, Status: http.StatusForbidden, Code: "owner_required", Detail: "only an owner can change an owner"},
	{Err: ErrLastOwner, Status: http.StatusConflict, Code: "last_owner", Detail: "the workspace must keep at least one owner"},
}
