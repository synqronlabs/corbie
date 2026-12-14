// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package outcomes turns delivery outcomes into what follows from them (core/docs/design/delivery.md,
// "Outcomes"). The senders, edge agents and relay, publish one DeliveryOutcome per attempt of a task
// to OUTCOMES and know nothing about what happens next; this service consumes them and:
//
//   - publishes the attempt's ledger events: an attempted event when the sender started delivery,
//     then one for the result;
//   - publishes the attempt's client status notification;
//   - returns a local DSN for a terminal failure of relayed inbound mail whose sender may receive
//     one, accepted through the accept path on the system pool.
//
// It acts only on what the outcome carries and never reads the task, which is gone by then
// (core/docs/design/delivery.md). Every step is safe to repeat: ledger events and DSN tasks have
// deterministic IDs, so an outcome redelivered after a failure writes each once.
package outcomes
