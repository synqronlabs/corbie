// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package recipientsets holds tenant recipient-set membership snapshots used
// by routing scripts (corbie.sets:contains and corbie.sets:any). Addresses are
// normalized through internal/mailaddr's provider-canonical form on both the
// stored and the runtime side, so provider-equivalent addresses match.
// Snapshots are scoped to one tenant by their loader; the lazy source loads at
// most once per evaluation so one script cannot observe changing membership
// mid-run. Load failures are returned to the caller, which treats them as
// infrastructure faults.
package recipientsets
