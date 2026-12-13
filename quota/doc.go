// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package quota enforces a workspace's effective limits. It is a library, not a resource: the
// control plane writes limit profiles, and the resources that create workspace-owned rows ask this
// package whether one more row fits. It holds no HTTP types and imports no resource package, so any
// resource and any service may use it (core/ARCHITECTURE.md, dependency rules).
//
// A negative limit means unlimited, and a write may reach a limit but not pass it. The checks read
// the effective limits and the workspace's current usage in one go; callers that must not race
// another create should run the check in the same transaction as the insert.
package quota
