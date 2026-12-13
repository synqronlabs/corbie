// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

import (
	"errors"
	"slices"
)

// DepKind is one resource kind a script may declare in its deps manifest.
type DepKind string

// Dependency kinds. Each resolves through the existing tenant-scoped query for
// that resource, plus the check the matching effect carries.
const (
	DepForward  DepKind = "forward"
	DepRelay    DepKind = "relay"
	DepStorage  DepKind = "storage"
	DepEndpoint DepKind = "endpoint"
	DepTemplate DepKind = "template"
	DepPool     DepKind = "pool"
	DepSets     DepKind = "sets"
)

// DepKinds lists every kind in manifest order.
var DepKinds = []DepKind{DepForward, DepRelay, DepStorage, DepEndpoint, DepTemplate, DepPool, DepSets}

// ErrDependencyUnresolved reports that a revision's declared dependency could
// not be resolved when the revision was loaded. It is an infrastructure
// fault: the listener cannot be evaluated honestly, so the message defers.
var ErrDependencyUnresolved = errors.New("script dependency is unresolved")

// Dependencies is a published revision's resolved manifest. Names lists the
// declared names by kind; PoolIDs maps each declared pool ref to the leased
// pool it resolved to at publish time. The runtime admits only declared
// names, so nothing outside the manifest is reachable.
type Dependencies struct {
	Names   map[DepKind][]string `json:"names"`
	PoolIDs map[string]string    `json:"pool_ids,omitempty"`
}

// Declares reports whether name is declared under kind.
func (d Dependencies) Declares(kind DepKind, name string) bool {
	return slices.Contains(d.Names[kind], name)
}

// Empty reports whether the manifest declares nothing.
func (d Dependencies) Empty() bool {
	for _, names := range d.Names {
		if len(names) > 0 {
			return false
		}
	}
	return true
}
