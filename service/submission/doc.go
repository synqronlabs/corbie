// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package submission authenticates SMTP clients, resolves one
// tenant-owned listener, validates submitted mail, evaluates its rules, and
// accepts the result through the accept package: the message is signed per
// recipient, stored once in the spool, and published as per-recipient tasks to
// the pool's own stream, EGRESS_<pool_id> on smtp.egress.pool.<pool_id>, plus
// facts to the MAIL_LEDGER stream. JetStream owns downstream task retry; publication is
// completed before SMTP success is returned. A scoped
// client Message-ID may derive the Nats-Msg-Id from tenant, listener, and
// recipient to suppress duplicate publication within JetStream's window, but
// this is not an exactly-once delivery guarantee. Authentication, domain
// grants, listener ownership, and resource reads remain tenant-bound throughout
// the session. Transient publication failures are returned to the SMTP client
// so it can retry; accepted work must never be reported before it is durable.
//
// # Transport and admission
//
// The server exposes STARTTLS with only AUTH PLAIN and LOGIN, enables SMTPUTF8,
// REQUIRETLS, CHUNKING, and BINARYMIME, rejects DSN parameters, and caps
// inherited Received headers at three. The SMTPUTF8 MAIL parameter is an
// assertion by the client, not a delivery requirement: the egress envelope's
// requires_smtputf8 is derived from the accepted envelope and headers instead
// of being copied from that parameter. The BODY=8BITMIME declaration is treated
// the same way: the egress body type is 8BITMIME only when the accepted body
// actually contains 8-bit bytes. Submitted messages are repaired for
// common RFC 5322 violations (trace-header ordering, an unbracketed
// Return-Path, missing Date/Message-ID/Sender, and empty or duplicate
// single-occurrence headers) before validation; disabling
// smtp_submission.header_fixups.enabled restores strict validation. TLS
// material is validated against the listener hostname at startup, enforces a
// minimum of TLS 1.2, and is re-read and atomically rotated for new handshakes
// on the configured refresh interval. MAIL, RCPT, and DATA each re-check that
// TLS is active and the session is authenticated, so no mail command succeeds
// without both.
//
// Authentication is database-backed rather than config-backed: the username is
// a listener credential username, candidates are loaded and verified with pkg/credentials,
// and exactly one match must resolve to one submission listener and tenant. The
// SASL authorization identity must equal the authentication identity, the
// listener must be a submission listener, and the listener tenant must match
// the credential tenant. The verified binding is stored for the connection and
// copied into Raven replacement sessions, including EHLO after AUTH.
//
// # Abuse controls and sender authorization
//
// New sessions are admitted against a per-source-IP token bucket and
// concurrent-session limit before authentication. Every connection holds a
// reservation until disconnect, reservations are renewed for long connections,
// and failed credentials consume a separate budget that temporarily locks
// authentication. Lockout and backend failures return generic temporary SMTP
// responses, and source IPs are not used as metric labels.
//
// Envelope and header sender domains must resolve to a verified tenant domain
// and appear in the authenticated listener's sending-domain policy, where a
// grant covers exactly its domain (a subdomain is onboarded and granted as its
// own domain). New listeners start with no grants and cannot send until the
// control-plane sets the allowlist; policy changes are bounded-stale under the
// policy cache.
//
// # Validation and canonicalization
//
// The DATA path parses and validates headers, validates visible From domains,
// strips trust-sensitive headers (DKIM/ARC/SPF/auth-result, Return-Path, and
// spam/virus verdict headers, keeping only the first Received), canonicalizes
// Bcc into the envelope, evaluates rules, applies non-terminal actions,
// resolves the terminal action, stamps X-Corbie-ID/Message-ID/
// X-Corbie-Original-Message-ID, writes the body to the pod's scratch volume,
// validates MIME, and builds tasks.
// Header syntax is validated before and after mutations, and the deduplicated
// envelope is capped at 100 recipients across RCPT TO, Bcc, and ADD_RECIPIENT.
// A body carrying 8-bit bytes while the envelope declared 7BIT (or omitted
// BODY) fails the spool read and is rejected permanently with 554 5.6.0, since
// resending identical content cannot succeed; genuine spool I/O failures remain
// transient 451 4.3.0.
//
// Routing runs the listener's published routing script once per transaction
// (internal/mailpolicy; docs/concepts/routing-scripts.md) against the session,
// envelope, and headers. Non-terminal intents are corbie.header edits and
// corbie.recipients:add; terminal intents are corbie.deliver:shared, corbie.deliver:dedicated,
// corbie.deliver:smarthost, corbie.drop, corbie.reject, and corbie.defer. A listener without a
// script delivers through the shared pool, and a script fault applies that same
// default; a script infrastructure fault answers 451 so the client retries.
//
// # Fanout and durability
//
// One SmtpEgressTask is built per recipient over one copy of the message in
// scratch: the headers every recipient shares, then the body. A message with
// several recipients gives each its own Message-ID, which travels in the
// task's header block below the DKIM signature that covers it. The copy is
// stored once, and the tasks are published only after it is
// (core/docs/design/delivery.md). Dedicated-pool tasks publish to
// smtp.egress.pool.<pool_id>; for the shared deliver action, accept chooses
// each recipient's pool among the workspace's leased pools, or the shared pools
// when it leases none; a smarthost relay publishes to its pool-bound subject,
// or accept chooses a relay pool for it. Before a message's
// dedicated-pool tasks are published, the pool must still be active and leased
// to each task tenant (checked once per message), so deleted or reassigned
// leases fail closed even with a cached script revision. Every subject is
// resolved before the first publish, and the tasks then publish concurrently
// (at most messaging.MaxConcurrentPublishes in flight), so a multi-recipient
// message waits about one JetStream acknowledgement rather than one per task.
// If publication fails partway through, the stored copy is kept because some
// tasks may already be queued, and the transaction receives a transient failure
// rather than an acceptance; deterministic task IDs make the sender's retry
// safe. A held workspace queues nothing: an access hold is refused at MAIL with
// 550 5.7.1, and an outbound hold with 451 4.7.1, so a short hold does not make
// a client bounce its queue.
//
// # Caches
//
// cache.go holds bounded expirable LRUs for listener credential candidates, listeners,
// sending-domain policies, verified domains, and auth results, plus 5 s caches
// for tenant suspension, the outbound abuse pause, and non-empty shared IP pool
// lists. Dedicated-pool lifecycle and lease checks run once per message, not
// per task. Published script revisions and their compiled programs are cached
// by internal/routingruntime and internal/mailpolicy. The model is bounded
// staleness, not instant invalidation; DB structs are cloned on read/write
// boundaries.
package submission
