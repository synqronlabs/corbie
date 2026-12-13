// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package rowclone makes defensive copies of sqlc database rows before they
// cross cache or API boundaries, including cloning pointer and byte-slice
// fields. It owns no persistent state, NATS subjects, retry behavior, or
// authorization decisions. Callers remain responsible for tenant-scoped
// queries; a copied row does not establish ownership or permission to use it.
package rowclone
