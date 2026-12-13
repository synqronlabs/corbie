// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package ippool is the control plane's IP inventory resource: pools, their addresses, and the
// dedicated leases that make a pool a workspace's own (core/docs/design/delivery.md, "IP
// inventory").
//
// It also owns the journal the control plane runs: converging each pool's EGRESS_<pool> stream and
// durable consumer, writing every agent's configuration entry to EDGE_AGENTS, and projecting
// suppressions to SUPPRESSION. Held workspaces in EDGE_HOLDS stay owned by tenant, which writes
// the entry whenever a hold changes. The edge-agent lifecycle (enrollment, credential rotation and
// revocation, reports, and the reconnect generation) lives here too, but the baseline has no
// queries for it yet; see the task report.
package ippool
