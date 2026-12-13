// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package smtp is the delivery core shared by the services that send a task to a remote SMTP
// server: edge, from a bound IP straight to the recipient's MX, and relay, through a smarthost.
//
// Sender handles one fetched task: it checks the task's lifetime, its workspace's holds, and on a
// retry its recipient's suppression; reads its message from SPOOL against the task's size and
// digest; delivers the header block and the message with the raven transport, over pooled
// connections within per-destination throttles; and publishes the attempt's DeliveryOutcome before
// it acknowledges the task, or negatively acknowledges it with the Retrier's delay. Where holds and
// suppression are read from, which source a task is sent from, and how tasks are fetched belong to
// the service that runs it.
package smtp
