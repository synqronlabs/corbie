// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package tenant

import (
	"errors"
	"net/http"
	"strings"

	"corbie.sh/controlplane/api"
)

// The workspace resource's domain errors.
var (
	// ErrNotFound is a slug that names no workspace.
	ErrNotFound = errors.New("tenant: not found")
	// ErrClosed is a write to a closed workspace.
	ErrClosed = errors.New("tenant: closed")
	// ErrSlugTaken is a new workspace whose slug another already has.
	ErrSlugTaken = errors.New("tenant: slug taken")
	// ErrHoldNotPublished is a hold change that committed but did not reach the edge agents'
	// bucket; repeating the request publishes it.
	ErrHoldNotPublished = errors.New("tenant: hold change not published")
)

// Errors is the resource's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "tenant_not_found", Detail: "tenant not found"},
	{Err: ErrClosed, Status: http.StatusConflict, Code: "tenant_closed", Detail: "the workspace is closed and cannot be changed"},
	{Err: ErrSlugTaken, Status: http.StatusConflict, Code: "tenant_conflict", Detail: "tenant slug already exists"},
	{Err: ErrHoldNotPublished, Status: http.StatusServiceUnavailable, Code: "hold_publish_failed",
		Detail: "the hold was saved but edge agents have not been told; repeat the request"},
}

// holdReason trims a hold's reason, which must say something.
func holdReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", api.Invalid("reason is required", api.FieldError{Pointer: "/reason", Code: "required", Detail: "reason must not be blank"})
	}
	return reason, nil
}
