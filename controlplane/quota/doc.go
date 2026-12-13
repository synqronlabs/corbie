// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package quota is the control plane's workspace quota resource: limit profiles, the profile
// assigned to a workspace, and the workspace's own overrides. It reports the effective limits and
// current usage, and it owns the platform-only operations that manage profiles.
//
// Limit profiles and overrides are core data (core/ARCHITECTURE.md, extension point 3). The
// contract's operation names still say Guardrail because the copied contract was not renamed;
// internally the resource uses limit-profile names.
package quota
