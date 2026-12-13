// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package forwarding is the control plane's SMTP forward destination resource: the addresses a
// workspace's routing scripts may forward mail to, and the proof that the workspace owns each one.
//
// A new destination starts pending and a routing script cannot use it until it is verified. The
// verification mail is a system mail job: this package queues it inside the transaction that
// changes the destination and never renders or sends it. The scheduler's system mail queue owns
// that half, so a destination's delivery status is read back from its latest job.
//
// Confirmation is unauthenticated: the mailed token is the whole authority, and it is spent exactly
// once. A platform administrator may instead verify a pending destination with a recorded reason.
package forwarding
