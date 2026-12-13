// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package natscallout authenticates client notification connections on
// the client-facing NATS tier and, when enabled, edge agents on the hub.
//
// # Edge agents
//
// AgentHandler answers the hub's callout. An agent signs the server's nonce
// with its nkey; the one active agent whose credential_ref is that public key is
// admitted to the bus account with the agent permission table of
// core/docs/design/delivery.md, scoped to the pools its IPs are in. Revocation
// is bounded by the agent JWT's lifetime, as below.
//
// # Role
//
// The internal cluster trusts service identities issued from configuration. A
// client cannot be given one of those: there are too many clients, they come and
// go with listener lifecycle, and their credentials are the control-plane API
// keys that already authenticate SMTP submission. This service is the bridge. It
// subscribes to the server's authorization callout subject
// ($SYS.REQ.USER.AUTH), verifies the listener credential a connecting client presented, and
// answers with a signed, short-lived NATS user JWT scoped to exactly one
// listener's notification consumer.
//
// # Authorization decisions
//
// A connection is admitted only when the presented key verifies against exactly
// one listener credential row and the referenced listener has notifications enabled. The
// user JWT it receives grants the minimum needed to drain that listener's
// durable consumer: pull and consumer-info subjects for its own durable,
// acknowledgements, the notification subjects it may receive, and one
// per-listener inbox prefix. An allow list closes everything else, including
// consumer creation, so a client cannot reach another listener's events or
// create a consumer over a wider filter. The service never mints stream,
// consumer, or account administration rights.
//
// # Failure budget
//
// Failed credentials are counted against a budget keyed by the credential username.
// The identity is the credential, not the client address: the callout sits
// behind an ingress, so the server-visible address is the ingress pod, and a
// source-keyed budget would let one attacker's bad keys lock out every client.
// A prefix cannot be swapped for another tenant's, so counting per prefix
// throttles the credential under attack and nobody else. This identity differs
// from the SMTP submission service's source-keyed budget, so the two are
// separate buckets on the same backend rather than one shared counter; see
// budget.go.
//
// # Revocation
//
// Revocation is bounded rather than immediate. A revoked key is refused on the
// next authentication once the verification cache entry expires, and an
// established connection ends when the user JWT it received expires. The cache
// TTL and the JWT lifetime are therefore both security parameters, not merely
// performance ones.
//
// # Wire protection
//
// The client's credential secret travels in the authorization request. With xkey
// configured, the request is sealed to this service's public curve key and the
// response is sealed to the one-time curve key the server generated for that
// connection, so a leaked subscription on $SYS.REQ.USER.AUTH cannot read the
// credential. Without it the credential crosses the subject in the clear; the
// server's publish protection is not confidentiality.
package natscallout
