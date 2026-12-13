// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package jobs defines stable scheduler job types, trigger subjects,
// resource identifiers, and dedupe-key helpers shared by control-plane
// producers and scheduler consumers. Its constants are a cross-service message
// contract: change them only with compatible producer and consumer updates.
// Durable job state and retry/lease behavior live in Postgres-backed scheduler
// code, not in this package; NATS messages only request reconciliation. Dedupe
// keys identify the resource being reconciled, and producers and consumers must
// keep tenant and resource identity paired so a hint cannot cross ownership
// boundaries. This package owns no mutable state and has no retry behavior.
package jobs
