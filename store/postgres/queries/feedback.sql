-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: InsertFeedbackSignal :one
INSERT INTO feedback_signals (
    signal_id,
    tenant_id,
    listener_id,
    recipient,
    normalized_recipient,
    signal_type,
    source,
    message_ref,
    task_id,
    stream_type,
    smtp_status_code,
    enhanced_status_code,
    diagnostic_text,
    occurred_at
) VALUES (
    $1,
    $2,
    sqlc.narg('listener_id'),
    $3,
    $4,
    $5,
    $6,
    sqlc.narg('message_ref'),
    sqlc.narg('task_id'),
    sqlc.narg('stream_type'),
    sqlc.narg('smtp_status_code'),
    sqlc.narg('enhanced_status_code'),
    sqlc.narg('diagnostic_text'),
    $7
)
ON CONFLICT (signal_id) DO UPDATE SET signal_id = EXCLUDED.signal_id
RETURNING *;

-- name: CountDistinctFeedbackTenantsForRecipient :one
SELECT COUNT(DISTINCT tenant_id)::bigint
FROM feedback_signals
WHERE normalized_recipient = $1
  AND occurred_at >= $2
  AND signal_type IN ('hard_bounce', 'spam_complaint', 'policy_violation');

-- name: CountSpamComplaintFeedbackForRecipient :one
SELECT COUNT(*)::bigint
FROM feedback_signals
WHERE normalized_recipient = $1
  AND occurred_at >= $2
  AND signal_type = 'spam_complaint';

-- name: InsertFeedbackDeliveryRef :one
INSERT INTO feedback_delivery_refs (
    token_hash,
    tenant_id,
    listener_id,
    recipient,
    normalized_recipient,
    stream_type,
    message_ref,
    task_id,
    mail_from,
    bounce_address,
    expires_at
) VALUES (
    $1,
    $2,
    sqlc.narg('listener_id'),
    $3,
    $4,
    sqlc.narg('stream_type'),
    sqlc.narg('message_ref'),
    sqlc.narg('task_id'),
    $5,
    $6,
    $7
)
ON CONFLICT (token_hash) DO UPDATE SET token_hash = EXCLUDED.token_hash
RETURNING *;

-- name: GetFeedbackDeliveryRefByTokenHash :one
SELECT *
FROM feedback_delivery_refs
WHERE token_hash = $1
  AND expires_at > CURRENT_TIMESTAMP;

-- name: InsertFeedbackLearningEvent :one
INSERT INTO feedback_learning_events (
    event_id,
    tenant_id,
    listener_id,
    disposition,
    status,
    matched_hash_kind,
    matched_hash,
    source_event_id,
    message_ref,
    task_id,
    direction,
    stream_type
) VALUES (
    $1,
    $2,
    sqlc.narg('listener_id'),
    $3,
    'accepted',
    $4,
    $5,
    sqlc.narg('source_event_id'),
    sqlc.narg('message_ref'),
    sqlc.narg('task_id'),
    sqlc.narg('direction'),
    sqlc.narg('stream_type')
)
ON CONFLICT (event_id) DO UPDATE SET event_id = EXCLUDED.event_id
RETURNING *;

-- name: UpdateFeedbackLearningEventStatus :one
UPDATE feedback_learning_events
SET status = $2,
    error_text = sqlc.narg('error_text'),
    completed_at = CURRENT_TIMESTAMP,
    updated_at = CURRENT_TIMESTAMP
WHERE event_id = $1
RETURNING *;
