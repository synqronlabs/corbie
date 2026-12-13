// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package probes provides health and readiness HTTP endpoints for runtime
// services. Health reports process liveness; readiness combines startup state
// with bounded dependency checks and must be wired to every dependency required
// for safe work. Probe responses expose failed dependency names rather than
// sensitive errors. The package owns no NATS subjects or durable state, and
// callers should surface probe-server failures as service lifecycle failures.
package probes
