// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package recipientset is the control plane's recipient-set resource: a workspace's named lists of
// email addresses, which routing scripts read through corbie.sets, and their members
// (core/ARCHITECTURE.md, "Control plane"). It does not decide what a set is used for; the routing
// runtime takes its snapshots from routing/recipientsets.
package recipientset
