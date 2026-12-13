// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package egresspool contains shared outbound IP-pool selection rules. Selection
// is deterministic for a normalized recipient and stream when the caller
// supplies the eligible pools in canonical order; callers must perform the
// tenant, lease, lifecycle, and stream-eligibility checks before invoking it.
// The package owns no NATS subjects or persistent state, and a selection error
// is returned to the caller rather than retried internally.
package egresspool
