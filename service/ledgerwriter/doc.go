// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package ledgerwriter persists append-only mail ledger events into ClickHouse.
//
// It consumes corbie.ledger.v1.MailEvent protobuf messages from JetStream and
// inserts them in batches for feedback, billing, abuse controls, and operational
// evidence. It owns fast durable inserts only: it does not interpret DSNs, apply
// suppressions, train spam/ham, compute message hashes or mailbox HMACs, decide
// billability, call one-click URLs, store raw .eml content, or run ClickHouse DDL
// (corbie migrate owns the ClickHouse DDL).
//
// # Event contract
//
// The wire contract is api/corbie/ledger/v1.MailEvent, published to
// ledger_writer.subject (default mail.events.v1). Required fields are event_id,
// occurred_at_unix_ms, schema_version, event_type, source_service, tenant_id,
// direction, and stream_type; listener_id and task_id are optional UUIDs.
// Message hashes and mailbox HMACs are optional but, when present, must be raw
// 32-byte SHA-256 values, and a mailbox HMAC requires mailbox_hmac_key_id so
// later services can reason about key rotation. Domains are stored in cleartext
// after trimming and lowercasing; full mailbox addresses are never stored, so
// producers must emit only keyed HMAC-SHA256 values for normalized addresses.
//
// # Schema and storage
//
// The versioned ClickHouse migrations create mail_events (append-only facts),
// mail_event_hashes (hash lookup projection), and materialized views for
// accepted .eml, rendered .eml, and body hashes. Both tables use
// ReplicatedReplacingMergeTree, are monthly partitioned by occurred_at, and use
// a 730 day TTL. mail_events is ordered by tenant and stable event identity; the
// hash projection is ordered for tenant/hash-kind/hash lookups and carries
// listener_id, direction, and stream_type so verified learning requests can
// select the right per-tenant/per-listener Rspamd corpus without joining
// mail_events. The ClickHouse database name comes from clickhouse.database and
// must already exist with the Replicated database engine.
//
// # Messaging and ack model
//
// The writer ensures ledger_writer.stream_name with its subject wildcard
// (default MAIL_LEDGER and mail.events.>), then creates a durable pull consumer
// with explicit acks, the configured consumer name, subject filter, batch size,
// ack wait, and max pending. Valid messages are acked only after their batch is
// inserted. Malformed or invalid messages are acked immediately and counted as
// invalid so poison messages cannot block the consumer; insert failures nack
// valid messages for redelivery. Batches are sorted by event_id with a
// deterministic ClickHouse insert deduplication token, and the Replacing engine
// is a second storage-level defense when a redelivery is regrouped.
package ledgerwriter
