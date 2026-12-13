// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package tenant is the control plane's workspace resource: a workspace's typed lifecycle state,
// resolving the workspace an operation names, the lifecycle hook, the workspace operations, and the
// hold API. A tenant is a workspace (core/ARCHITECTURE.md, "Terms"). Every other resource package may
// import it for tenant resolution, and it imports none of them.
package tenant

import (
	"time"

	"uuid"

	db "corbie.sh/store/postgres/gen"
)

// State is a workspace's lifecycle state. It has two values; every other restriction on a workspace
// is a hold, and resources never compare the stored strings.
type State int

const (
	// Active accepts reads and writes.
	Active State = iota + 1
	// Closed is read-only for the workspace's members until it is deleted.
	Closed
)

// String is the state's name in the API.
func (s State) String() string {
	if s == Closed {
		return "closed"
	}
	return "active"
}

// Tenant is a resolved workspace.
type Tenant struct {
	ID        uuid.UUID
	Slug      string
	State     State
	CreatedAt time.Time
	// ClosedAt is set for a closed workspace.
	ClosedAt *time.Time
}

// Held is the scopes a workspace is held in, without who holds it or why.
type Held struct {
	Access   bool
	Outbound bool
}

// Summary is a workspace with the scopes it is held in, as a list shows it.
type Summary struct {
	Tenant
	Held Held
}

// fromRow types a stored workspace. A closed workspace is stored as closing until its deletion; any
// status but active is read as closed, so an unexpected row is never writable.
func fromRow(row db.Tenant) Tenant {
	t := Tenant{ID: row.ID, Slug: row.Slug, State: Active}
	if row.CreatedAt.Valid {
		t.CreatedAt = row.CreatedAt.Time.UTC()
	}
	if row.Status != "active" {
		t.State = Closed
	}
	if row.ClosingAt.Valid {
		closedAt := row.ClosingAt.Time.UTC()
		t.ClosedAt = &closedAt
	}
	return t
}
