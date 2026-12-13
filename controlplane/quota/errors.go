// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package quota

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The quota resource's domain errors.
var (
	// ErrProfileNotFound is a limit profile that does not exist.
	ErrProfileNotFound = errors.New("quota: limit profile not found")
	// ErrProfileConflict is a profile creation that collides with an existing profile or default.
	ErrProfileConflict = errors.New("quota: limit profile already exists or default profile already set")
	// ErrDefaultProfile is a change that would leave the active default profile unset or inactive.
	ErrDefaultProfile = errors.New("quota: the default limit profile must remain active and default")
	// ErrDefaultProfileDelete is a deletion of the active default profile.
	ErrDefaultProfileDelete = errors.New("quota: default limit profile cannot be deleted")
	// ErrDefaultProfileSet is an update that would set a second default profile.
	ErrDefaultProfileSet = errors.New("quota: default profile already set")
	// ErrProfileInactive is an assignment of a profile that is not active.
	ErrProfileInactive = errors.New("quota: limit profile is not active")
	// ErrProfileAssigned is a deletion of a profile one or more workspaces still use.
	ErrProfileAssigned = errors.New("quota: limit profile is assigned to tenants")
	// ErrAssignmentNotFound is an assignment whose workspace or profile does not exist.
	ErrAssignmentNotFound = errors.New("quota: tenant or limit profile not found")
)

// Errors is the resource's table in the one error mapping. The codes are the contract's.
var Errors = []api.Mapping{
	{Err: ErrProfileNotFound, Status: http.StatusNotFound, Code: "guardrail_profile_not_found", Detail: "guardrail profile not found"},
	{Err: ErrProfileConflict, Status: http.StatusConflict, Code: "guardrail_profile_conflict", Detail: "guardrail profile already exists or default profile already set"},
	{Err: ErrDefaultProfile, Status: http.StatusConflict, Code: "guardrail_profile_conflict", Detail: "the default guardrail profile must remain active and default"},
	{Err: ErrDefaultProfileDelete, Status: http.StatusConflict, Code: "guardrail_profile_conflict", Detail: "default guardrail profile cannot be deleted"},
	{Err: ErrDefaultProfileSet, Status: http.StatusConflict, Code: "guardrail_profile_conflict", Detail: "default profile already set"},
	{Err: ErrProfileInactive, Status: http.StatusConflict, Code: "guardrail_profile_inactive", Detail: "guardrail profile is not active"},
	{Err: ErrProfileAssigned, Status: http.StatusConflict, Code: "guardrail_profile_conflict", Detail: "guardrail profile is assigned to tenants"},
	{Err: ErrAssignmentNotFound, Status: http.StatusNotFound, Code: "tenant_or_guardrail_profile_not_found", Detail: "tenant or guardrail profile not found"},
}
