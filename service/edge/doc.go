// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package edge is the edge agent (core/docs/design/delivery.md, "Edge agents"): it runs on a
// machine that holds sending IPs and delivers its pools' tasks from those IPs, depending on NATS
// alone.
//
// The agent watches its configuration in EDGE_AGENTS and the held workspaces in EDGE_HOLDS, and runs
// one fetch loop per pool its active IPs are in. A loop reserves an IP for each task before it
// fetches, within the IP's warmup, its deliveries in flight, and the machine's, so a pool whose
// IPs are young fetches fewer tasks and its other agents take the rest. Each task is checked in
// order: its lifetime, its workspace's holds, and on a retry its recipient's suppression; then its
// message is read from SPOOL and checked against the task's size and digest, and the task's header
// block followed by the message is delivered with the delivery core from the reserved IP.
//
// Every attempt publishes one DeliveryOutcome to OUTCOMES before the task is acknowledged, or
// negatively acknowledged with its retry delay; the agent knows nothing about what follows. An
// outcome that cannot be published leaves the task unacknowledged, so an agent that dies holding
// one leaves it to another agent once the pool consumer's acknowledgement wait passes.
//
// The agent counts each IP's sends per UTC day, saves the counts to its data directory, and reports
// them every minute with its IPs' FCrDNS results, its capacity, version, and configuration
// generation. A change of generation means a change of pools, so Run returns ErrReconfigured and
// the caller reconnects for a new grant.
//
// The delivery core applies MTA-STS and DANE for direct MX delivery. With edge.telemetry enabled,
// the agent pushes attempt metrics, queue and capacity timings, and per-attempt span events over
// OTLP; without an endpoint the instruments are no-ops.
package edge
