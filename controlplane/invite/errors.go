// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package invite

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The invite resource's domain errors.
var (
	// ErrNotFound is an invite that is unknown, used, revoked, or expired.
	ErrNotFound = errors.New("invite: not found")
	// ErrAlreadyMember is an acceptance by someone who already belongs to the workspace.
	ErrAlreadyMember = errors.New("invite: already a member")
	// ErrNotAwaiting is a confirmation of an invite whose acceptance does not wait for one.
	ErrNotAwaiting = errors.New("invite: not awaiting confirmation")
	// ErrOwnerOnly is an owner invite, or the confirmation of one, by someone who is not an owner.
	ErrOwnerOnly = errors.New("invite: only an owner can invite an owner")
)

// Errors is the resource's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "invite_not_found", Detail: "the invite is unknown, used, revoked, or expired"},
	{Err: ErrAlreadyMember, Status: http.StatusConflict, Code: "already_member", Detail: "you already belong to this workspace"},
	{Err: ErrNotAwaiting, Status: http.StatusConflict, Code: "invite_not_awaiting_confirmation", Detail: "the invite's acceptance does not wait for confirmation"},
	{Err: ErrOwnerOnly, Status: http.StatusForbidden, Code: "owner_required", Detail: "only an owner can invite an owner"},
}
