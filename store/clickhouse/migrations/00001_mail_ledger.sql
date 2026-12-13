-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- +goose NO TRANSACTION
-- +goose Up
CREATE TABLE IF NOT EXISTS mail_events
(
    event_id UUID,
    occurred_at DateTime64(3, 'UTC'),
    task_originated_at Nullable(DateTime64(3, 'UTC')),
    event_date Date MATERIALIZED toDate(occurred_at),
    schema_version UInt32,
    event_type LowCardinality(String),
    source_service LowCardinality(String),
    tenant_id UUID,
    listener_id UUID,
    direction LowCardinality(String),
    stream_type LowCardinality(String),
    delivery_channel LowCardinality(String),
    task_class LowCardinality(String),
    message_ref String,
    task_id UUID,
    sender_domain LowCardinality(String),
    recipient_domain LowCardinality(String),
    sender_hmac_sha256 String,
    recipient_hmac_sha256 String,
    mailbox_hmac_key_id LowCardinality(String),
    accepted_eml_sha256 String,
    rendered_eml_sha256 String,
    body_sha256 String,
    size_bytes UInt64,
    usage_metric LowCardinality(String),
    usage_units UInt64,
    smtp_status_code UInt16,
    enhanced_status_code LowCardinality(String),
    attempt UInt64,
    status_code UInt32,
    feedback_signal_type LowCardinality(String),
    suppression_scope LowCardinality(String),
    suppression_reason LowCardinality(String),
    suppression_feedback_count UInt64
)
ENGINE = ReplicatedReplacingMergeTree(schema_version)
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, event_id)
TTL occurred_at + INTERVAL 730 DAY;

CREATE TABLE IF NOT EXISTS mail_event_hashes
(
    tenant_id UUID,
    hash_kind LowCardinality(String),
    hash String,
    listener_id UUID,
    direction LowCardinality(String),
    stream_type LowCardinality(String),
    occurred_at DateTime64(3, 'UTC'),
    event_id UUID,
    schema_version UInt32,
    message_ref String,
    task_id UUID
)
ENGINE = ReplicatedReplacingMergeTree(schema_version)
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, hash_kind, hash, event_id)
TTL occurred_at + INTERVAL 730 DAY;

CREATE MATERIALIZED VIEW IF NOT EXISTS mail_event_hashes_accepted_mv TO mail_event_hashes AS
SELECT
    tenant_id,
    'accepted_eml_sha256' AS hash_kind,
    accepted_eml_sha256 AS hash,
    listener_id,
    direction,
    stream_type,
    occurred_at,
    event_id,
    schema_version,
    message_ref,
    task_id
FROM mail_events
WHERE length(accepted_eml_sha256) = 32;

CREATE MATERIALIZED VIEW IF NOT EXISTS mail_event_hashes_rendered_mv TO mail_event_hashes AS
SELECT
    tenant_id,
    'rendered_eml_sha256' AS hash_kind,
    rendered_eml_sha256 AS hash,
    listener_id,
    direction,
    stream_type,
    occurred_at,
    event_id,
    schema_version,
    message_ref,
    task_id
FROM mail_events
WHERE length(rendered_eml_sha256) = 32;

CREATE MATERIALIZED VIEW IF NOT EXISTS mail_event_hashes_body_mv TO mail_event_hashes AS
SELECT
    tenant_id,
    'body_sha256' AS hash_kind,
    body_sha256 AS hash,
    listener_id,
    direction,
    stream_type,
    occurred_at,
    event_id,
    schema_version,
    message_ref,
    task_id
FROM mail_events
WHERE length(body_sha256) = 32;

-- +goose Down
DROP VIEW IF EXISTS mail_event_hashes_body_mv;
DROP VIEW IF EXISTS mail_event_hashes_rendered_mv;
DROP VIEW IF EXISTS mail_event_hashes_accepted_mv;
DROP TABLE IF EXISTS mail_event_hashes;
DROP TABLE IF EXISTS mail_events;
