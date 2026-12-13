// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package feedback consumes normalized feedback and raw DSN/ARF reports,
// handles one-click unsubscribe and verified learning requests, and applies
// tenant or global suppression policy. It consumes the configured
// SMTP_FEEDBACK stream subjects feedback.signals.v1 and feedback.reports.v1
// (configurable through smtp_feedback.subject and smtp_feedback.raw_subject)
// and persists outcomes in Postgres; MailEvent facts go to the MAIL_LEDGER
// stream. Consumers NAK transient dependency failures for redelivery
// (MaxDeliver is 10), while
// oversized, malformed, uncorrelated, or non-actionable reports are
// acknowledged without suppression. Raw-report signal IDs are deterministic
// from report ID, delivery token, and signal type. Tokens must resolve to the
// stored tenant/listener/task tuple before state changes; duplicate reports
// must not cross tenant boundaries or weaken suppression ownership.
//
// # Ingress contracts
//
// One-click unsubscribe is served as POST /v1/feedback/unsubscribe/{token} with
// the RFC 8058 body List-Unsubscribe=One-Click. The token carries tenant,
// listener, recipient, stream type, task id, and bounded tenant forwarding URLs
// that were already RFC 8058 compatible; forwarding is best-effort through the
// guarded outbound client, which requires absolute public HTTPS URLs and rejects
// redirects and private, loopback, and link-local destinations.
//
// Raw reports are published by smtp-mta to smtp_feedback.raw_subject. The
// service parses multipart DSN and ARF reports and correlates them through the
// signed Corbie feedback token from the bounce recipient, DSN
// Original-Envelope-Id, or the X-Corbie-Feedback-ID original-message header.
// Uncorrelated reports are acknowledged without suppression. Normalized
// asynchronous feedback uses api/corbie/feedback/v1 signals: hard bounce, spam
// complaint, and policy violation.
//
// Tenant spam/ham learning is submitted with the same Basic-auth listener credential
// username/secret issued for SMTP submission and content type message/rfc822.
// The submitted .eml is not stored: the service hashes the raw body and looks
// for rendered_eml_sha256 first, then accepted_eml_sha256, in ClickHouse
// mail_event_hashes. Matching is exact: the posted bytes must hash to a stored
// hash, so re-encoded line endings or stripped headers cannot match. Accepted
// inbound bytes are indexed because smtp-mta records accepted_eml_sha256 on the
// MESSAGE_MTA_ACCEPTED fact, which is the same content a client retrieves from
// the raw_email access it receives on the notification stream or in a webhook
// payload, including the Authentication-Results header the MTA prepends.
// Rendered hashes index egress task artifacts; for inbound copies they can be
// byte-identical to the accepted hash, so either lookup identifies the same
// bytes. The matched row supplies the
// authoritative listener_id for the per-tenant/per-listener Rspamd corpus. Each
// attempt is recorded durably before Rspamd is called, then marked learned or
// failed; with rspamd disabled the endpoints return 503. Every attempt is
// counted under operation tenant_learning with a terminal outcome, an evidence
// miss is logged with the tenant and submitted hash, and the 404 response body
// carries the request trace_id so a miss can be correlated server-side.
//
// # Suppression model
//
// One-click unsubscribe writes tenant suppressions with reason unsubscribe.
// Hard bounces and policy violations write tenant suppressions with reason
// bounce. Spam complaints write global suppressions immediately with reason
// spam_complaint. For other feedback the service counts distinct tenants that
// reported the same normalized recipient over
// smtp_feedback.global_suppression.window_days and, once
// distinct_tenant_threshold is reached, writes a global suppression using the
// strongest observed reason.
//
// # Operational security
//
// GET /healthz is process liveness and GET /readyz checks Postgres, NATS,
// ClickHouse, and the Rspamd controller when learning is enabled, returning 503
// when a required dependency is not ready. Learning endpoints have process-local
// concurrency and rate limits, and production ingress should still enforce edge
// limits. Where NATS auth is enabled, smtp-feedback must be the only consumer of
// normalized and raw feedback, only trusted internal producers should publish
// normalized signals, smtp-mta publishes raw reports to raw_subject, and
// smtp-feedback publishes resulting MailEvents to the ledger subject.
package feedback
