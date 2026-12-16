// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The routing-script resource's domain errors.
var (
	// ErrListenerNotFound is a listener the workspace does not have.
	ErrListenerNotFound = errors.New("routingscript: listener not found")
	// ErrRevisionNotFound is a revision the listener does not have.
	ErrRevisionNotFound = errors.New("routingscript: script revision not found")
	// ErrNotPublished is an export of a listener with no live revision.
	ErrNotPublished = errors.New("routingscript: the listener has no published routing script")
	// ErrNotPublishable is a revision that did not compile, so it can never go live.
	ErrNotPublishable = errors.New("routingscript: the revision has validation errors")
	// ErrNotSimulatable is a simulation of a revision that did not compile.
	ErrNotSimulatable = errors.New("routingscript: the revision has validation errors and cannot be simulated")
	// ErrNotRollbackable is a rollback to a revision that was never published.
	ErrNotRollbackable = errors.New("routingscript: the revision was never published")
	// ErrDependenciesInvalid is a revision whose manifest no longer resolves against the
	// workspace's resources.
	ErrDependenciesInvalid = errors.New("routingscript: a resource the script depends on is no longer usable")
	// ErrDependenciesChanged is a revision whose pool ref now resolves to a different pool. A
	// saved revision's manifest is immutable, so the author must save a new revision.
	ErrDependenciesChanged = errors.New("routingscript: a dependency now resolves differently")
	// ErrDependencyUnavailable is a resource removed or deactivated between the recheck and the
	// dependency mirror write.
	ErrDependencyUnavailable = errors.New("routingscript: a resource the script depends on was deactivated or removed")
	// ErrSourceQuotaExceeded is a draft whose source is larger than the workspace's cap.
	ErrSourceQuotaExceeded = errors.New("routingscript: script source is larger than this workspace allows")
	// ErrBodyAccessNotMTA is a body-access change to a listener that is not for inbound mail.
	ErrBodyAccessNotMTA = errors.New("routingscript: body access is only available on mta listeners")
	// ErrBodyAccessRequired is a publish or simulation of a script that uses mail.body on a
	// listener whose body access is off.
	ErrBodyAccessRequired = errors.New("routingscript: script uses mail.body while body access is disabled")
	// ErrBodyAccessInUse is an attempt to turn body access off while the live script uses
	// mail.body.
	ErrBodyAccessInUse = errors.New("routingscript: the live script uses mail.body")
	// ErrFixtureInvalid is a simulation fixture the simulator cannot turn into facts.
	ErrFixtureInvalid = errors.New("routingscript: the simulation fixture is invalid")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrListenerNotFound, Status: http.StatusNotFound, Code: "listener_not_found", Detail: "listener not found"},
	{Err: ErrRevisionNotFound, Status: http.StatusNotFound, Code: "script_revision_not_found", Detail: "script revision not found"},
	{Err: ErrNotPublished, Status: http.StatusNotFound, Code: "script_not_published", Detail: "the listener has no published routing script"},
	{Err: ErrNotPublishable, Status: http.StatusUnprocessableEntity, Code: "script_revision_not_publishable", Detail: "the revision has validation errors; fix them and save a new revision"},
	{Err: ErrNotSimulatable, Status: http.StatusUnprocessableEntity, Code: "script_revision_not_publishable", Detail: "the revision has validation errors; fix them before simulating"},
	{Err: ErrNotRollbackable, Status: http.StatusUnprocessableEntity, Code: "script_revision_not_rollbackable", Detail: "only a previously published revision can be rolled back to"},
	{Err: ErrDependenciesInvalid, Status: http.StatusUnprocessableEntity, Code: "script_dependencies_invalid", Detail: "a resource the script depends on is no longer usable"},
	{Err: ErrDependenciesChanged, Status: http.StatusConflict, Code: "script_dependencies_changed", Detail: "a dependency now resolves differently than when the revision was saved; save a new revision"},
	{Err: ErrDependencyUnavailable, Status: http.StatusConflict, Code: "script_dependency_unavailable", Detail: "a resource the script depends on was deactivated or removed"},
	{Err: ErrSourceQuotaExceeded, Status: http.StatusTooManyRequests, Code: "script_source_quota_exceeded", Detail: "script source is larger than this workspace allows"},
	{Err: ErrBodyAccessNotMTA, Status: http.StatusUnprocessableEntity, Code: "validation_failed", Detail: "body access is only available on mta listeners"},
	{Err: ErrBodyAccessRequired, Status: http.StatusUnprocessableEntity, Code: "validation_failed", Detail: "script uses mail.body but the listener's body access is disabled"},
	{Err: ErrBodyAccessInUse, Status: http.StatusConflict, Code: "script_body_access_in_use", Detail: "the live script uses mail.body; remove or replace it before turning body access off"},
	{Err: ErrFixtureInvalid, Status: http.StatusUnprocessableEntity, Code: "simulation_fixture_invalid", Detail: "the simulation fixture is invalid"},
}
