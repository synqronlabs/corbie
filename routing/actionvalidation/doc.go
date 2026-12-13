// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package actionvalidation validates routing-action JSON payloads and shares
// the action contract between the control plane and runtime evaluators. The
// registry is the source of truth for action names, terminality, payload types,
// and listener applicability; validation here is syntactic and does not grant
// access to referenced tenant resources. Callers must resolve every reference
// under the owning tenant before use. The package owns no NATS subjects or
// durable state, and its deterministic validation errors are not retried.
package actionvalidation
