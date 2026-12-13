// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package mta accepts public inbound SMTP, resolves each recipient to a
// verified tenant-owned route, evaluates MTA policy independently per
// recipient by running the listener's published routing script (see
// internal/mailpolicy and docs/concepts/routing-scripts.md), and accepts the
// result through the accept package: each distinct copy of the message is
// signed, stored once in the spool, and published with its tasks to the
// pool's stream (EGRESS_<pool_id> on smtp.egress.pool.<pool_id>), relays'
// included, and S3_EGRESS (s3.egress) as appropriate, plus facts to
// the MAIL_LEDGER stream.
// The shared actionvalidation registry defines the task action names and
// payload types the script's intents map to. JetStream is the downstream retry
// mechanism; SMTP success is returned only after all required work is
// published. A transaction's tasks publish concurrently (at most
// messaging.MaxConcurrentPublishes in flight) once every subject is resolved,
// each followed by its own ledger fact. Scoped message/task IDs make duplicate publication safe within
// JetStream's window, not exactly-once. Each recipient context must retain its
// resolved tenant and listener so it cannot borrow another tenant's script or
// integrations. Invalid tasks and terminal outcomes are handled explicitly;
// transient storage or publish failures return a temporary SMTP failure rather
// than accepting and losing the message.
//
// # Routing and tenancy
//
// Each accepted recipient becomes its own routing context. The service does not
// make one policy decision per SMTP transaction: every RCPT TO domain is
// resolved independently, unknown or unverified domains are rejected at RCPT
// time with the same generic 550, and after DATA the message fans out into one
// context per accepted recipient. A terminal action in one context never
// affects siblings, and a mixed transaction may suppress some contexts while
// accepting the rest. Rejecting every accepted context is the only case that
// returns an SMTP rejection for the whole transaction. A deferral from any
// context (corbie.defer, or a script infrastructure fault) answers the whole
// transaction with a temporary failure before anything is published, so the
// sender's retry cannot run a sibling's side effects twice. Every context's
// script shares one 2 s transaction budget.
//
// # Message authentication and verdicts
//
// authentication.go verifies SPF, DKIM, DMARC, and ARC once from the raw
// message and reuses the result across contexts; the result is exposed to
// scripts as mail.auth.spf, mail.auth.dkim, mail.auth.dmarc, and mail.auth.arc.
// SPF needs only the client, HELO, and envelope sender, so the session starts
// it at the transaction's first routed recipient (never for refused or
// feedback recipients) and DATA reuses the result; MAIL, RSET, and QUIT cancel
// it. Every inbound message copy published to S3, SMTP_FORWARD, RELAY, or the
// acceptance notification carries a prepended
// Authentication-Results header naming the MTA as the verifying service. The
// MESSAGE_MTA_ACCEPTED accepted_eml_sha256 covers that emitted copy rather than
// the canonical spool, so ClickHouse learning evidence matches the bytes a
// client can download. Rspamd scanning is gated per tenant by the
// inbound_spam_scan feature setting. A quota-lookup failure
// temporarily rejects the transaction so it cannot silently enable scanning,
// while a scan failure is recorded and kept observable without failing message
// processing. The message is scanned once per listener with every recipient on
// that listener, since they share its Bayes corpus and verdict. Listener scans
// run in the background (at most four at once) while authentication runs, so
// DATA waits for the slower of the two rather than their sum. A completed
// scan counts one rspamd.scan_unit on the listener's MESSAGE_MTA_ACCEPTED
// ledger event, so DATA makes no usage database write.
//
// # Routing scripts and intents
//
// Each context runs the listener's published routing script against the
// corbie/mail/v1 facts (envelope, headers, session, route, auth, verdicts;
// the body only when the listener grants script body access). A listener
// without a script drops, and a script fault applies that same default. The
// script stages intents: non-terminal corbie.forward:smtp, corbie.archive:s3, and
// corbie.header edits, and one terminal (corbie.relay:smtp, corbie.reply, corbie.drop,
// corbie.reject, or corbie.defer); resolveScriptOutcome maps them to tasks.
// corbie.forward:smtp requires at least one aligned DKIM pass and a tenant-owned
// verified destination, rechecked against PostgreSQL at execution time; a
// forward that fails either check is skipped and recorded rather than failing
// the message. Header edits rewrite only the raw header block and never touch
// a header a passing DKIM signature covers, so signed bytes survive relay.
// Forward and SRS-return traffic is
// classified as system traffic and selected from a shared system IP pool.
// Tasks published from accepted inbound mail derive the egress envelope's
// requires_smtputf8 from the accepted envelope and headers rather than copying
// the client's SMTPUTF8 MAIL parameter, and the egress body type is 8BITMIME
// only when the accepted body contains 8-bit bytes; generated auto-reply and
// SRS-return messages derive both from their own content.
//
// # Auto-reply and SRS safeguards
//
// Auto replies require an active template, cap rendered source at 1 MiB, derive
// the recipient from the envelope sender, suppress null reverse-path senders to
// avoid backscatter, and require a verified tenant sending domain plus a shared
// system IP pool. SRS returns are accepted only for a null reverse path with a
// valid signature and an unexpired database reference, bypass tenant routing,
// and suppress reports with more than one matching recipient block; a
// (token, canonical report hash) claim prevents duplicate relay.
//
// # Caches and spooling
//
// cache.go holds bounded in-process caches for listeners, auto-reply
// templates, rspamd entitlements, recipient sets, and rate-limit policies, and
// short (5 s) caches for authorization reads: inbound routes (misses
// included), tenant suspension, verified forward destinations, and auto-reply
// sending domains. Shared IP pool lists are cached for 5 s when non-empty.
// Script revisions and compiled programs are cached by internal/routingruntime
// and internal/mailpolicy. DB structs are cloned on read/write boundaries, and
// edits are visible once their TTL expires.
// Message content is written to a body file in the pod's scratch volume,
// MIME-validated, written as a validated raw message, then copied once per
// distinct copy (scratch_copies.go) before accept stores each copy. A pod past
// its session or scratch cap answers new sessions 421 (accept.Capacity).
package mta
