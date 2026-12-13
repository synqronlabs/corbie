// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package tenant

import "context"

// Lifecycle is told about a workspace's lifecycle changes (core/ARCHITECTURE.md, extension point 2).
// Each call happens after the change has committed. An error is logged and never fails or undoes
// the change, so an implementation that must not lose a call records its intent durably and
// retries; every call may repeat, so each must be idempotent.
type Lifecycle interface {
	// Closed is called after a workspace closes.
	Closed(ctx context.Context, t Tenant) error
}

// NopLifecycle is core's Lifecycle: it does nothing.
type NopLifecycle struct{}

// Closed does nothing.
func (NopLifecycle) Closed(context.Context, Tenant) error { return nil }
