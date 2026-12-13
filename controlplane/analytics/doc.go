// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package analytics is the control plane's mail analytics resource: tenant-scoped aggregates over
// the ClickHouse mail ledger (core/ARCHITECTURE.md, "Control plane").
//
// Every operation reads only the resolved workspace's ledger facts: each ClickHouse query filters
// by tenant_id, and a listener's display name is resolved through that workspace's listeners, so no
// query aggregates across workspaces. The ledger is append-only and eventually consistent, and the
// responses say so: queried_at is not a completeness watermark.
package analytics
