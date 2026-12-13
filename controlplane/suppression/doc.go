// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package suppression is the control plane's suppression resource: a workspace's own suppression
// list and the platform's global list (core/ARCHITECTURE.md, "Control plane").
//
// A tenant suppression blocks outbound mail to one address from one workspace; a global suppression
// blocks it from every workspace. The two lists are independent: a tenant operation reads and writes
// only the workspace's rows, so it can neither hide nor change a global row, and a global operation
// touches no workspace's rows. Addresses are stored in the lowercase addr-spec form the API shows
// and keyed by the provider-canonical mailbox from mail/mailaddr, so provider-equivalent addresses
// share one row.
//
// Suppressions written by feedback carry a source and are system-managed: the tenant API reports
// them but refuses to change or delete them.
package suppression
