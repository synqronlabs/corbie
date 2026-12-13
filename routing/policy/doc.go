// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package policy is the routing-script policy layer: the `corbie` effect
// surface, intent validation, outcome mapping, the deps manifest, and the
// save-time validator. It runs tenant scripts through internal/luabox and
// reads facts from internal/mailfacts.
//
// A script stages intents; the platform validates them after the script
// returns and the caller executes them. Every invariant stays outside tenant
// code: resource names must be declared in the revision's deps manifest,
// every wire-bound string is re-validated, header edits on inbound mail never
// touch a header a passing DKIM signature covers, forward requires an aligned
// DKIM pass, and reject/defer codes stay in range.
//
// Outcomes. A non-terminal intent that fails an execution-time check is
// skipped and recorded and never changes the terminal. A script fault
// (runtime error, deadline, memory, invalid effect, budget exhaustion)
// discards staged intents and applies the listener-type default: submission
// delivers through the shared pool and MTA drops. Log lines survive a fault.
// Infrastructure faults (an unresolved dependency, a sandbox or recipient-set
// failure) are returned as errors and the caller answers 451.
//
// Quarantine is per process and per listener revision: after
// QuarantineFaults faults within QuarantineWindow the listener uses its type
// default without running the script until the window clears. A new revision
// has a new key, so publishing clears quarantine immediately.
//
// See docs/concepts/routing-scripts.md for the tenant-facing contract.
package policy
