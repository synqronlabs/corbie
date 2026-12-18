-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: UpsertMTARecipientOutcome :one
INSERT INTO mta_recipient_outcomes (
    id,
    tenant_id,
    listener_id,
    message_ref,
    recipient_ordinal,
    recipient_domain,
    script_revision_id,
    used_listener_default,
    terminal_action,
    disposition,
    smtp_status_code,
    enhanced_status_code,
    audit_reason
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13
)
ON CONFLICT (id) DO UPDATE SET
    audit_reason = EXCLUDED.audit_reason
RETURNING *;

-- name: InsertGeneratedTaskOutbox :one
WITH inserted AS (
    INSERT INTO smtp_generated_task_outbox (
        id,
        owner_service,
        kind,
        dedupe_key,
        task_id,
        source_task_id,
        tenant_id,
        listener_id,
        subject,
        task_payload,
        ledger_event_payload
    ) VALUES (
        $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
    )
    ON CONFLICT (owner_service, kind, dedupe_key) DO NOTHING
    RETURNING *
)
SELECT * FROM inserted
UNION ALL
SELECT *
FROM smtp_generated_task_outbox
WHERE owner_service = $2
  AND kind = $3
  AND dedupe_key = $4
LIMIT 1;

-- name: GetGeneratedTaskOutboxByDedupe :one
SELECT *
FROM smtp_generated_task_outbox
WHERE owner_service = $1
  AND kind = $2
  AND dedupe_key = $3;

-- name: InsertSRSReturnReceiptAndOutbox :one
WITH receipt AS (
    INSERT INTO forwarding_srs_return_receipts (
        token_hash,
        message_fingerprint,
        tenant_id,
        listener_id,
        forward_task_id,
        outbox_id,
        disposition,
        smtp_status_code,
        enhanced_status_code
    )
    SELECT
        sqlc.arg(token_hash)::bytea,
        sqlc.arg(message_fingerprint)::bytea,
        ref.tenant_id,
        ref.listener_id,
        ref.task_id,
        CASE WHEN sqlc.arg(create_outbox)::boolean THEN sqlc.arg(outbox_id)::uuid ELSE NULL END,
        sqlc.arg(disposition)::text,
        sqlc.arg(smtp_status_code)::integer,
        sqlc.arg(enhanced_status_code)::text
    FROM forwarding_srs_refs AS ref
    WHERE ref.token_hash = sqlc.arg(token_hash)::bytea
      AND ref.expires_at > CURRENT_TIMESTAMP
    ON CONFLICT (token_hash, message_fingerprint) DO NOTHING
    RETURNING tenant_id, listener_id, forward_task_id
), outbox AS (
    INSERT INTO smtp_generated_task_outbox (
        id,
        owner_service,
        kind,
        dedupe_key,
        task_id,
        source_task_id,
        tenant_id,
        listener_id,
        subject,
        task_payload,
        ledger_event_payload,
        traceparent
    )
    SELECT
        sqlc.arg(outbox_id)::uuid,
        'smtp-mta',
        'srs_return',
        sqlc.arg(outbox_dedupe_key)::bytea,
        sqlc.arg(outbox_task_id)::uuid,
        receipt.forward_task_id,
        receipt.tenant_id,
        receipt.listener_id,
        sqlc.arg(outbox_subject)::text,
        sqlc.arg(outbox_task_payload)::bytea,
        sqlc.narg(ledger_event_payload)::bytea,
        sqlc.arg(outbox_traceparent)::text
    FROM receipt
    WHERE sqlc.arg(create_outbox)::boolean
    ON CONFLICT (owner_service, kind, dedupe_key) DO NOTHING
)
SELECT EXISTS(SELECT 1 FROM receipt) AS inserted;

-- name: ClaimNextGeneratedTaskOutbox :one
WITH candidate AS (
    SELECT id
    FROM smtp_generated_task_outbox
    WHERE smtp_generated_task_outbox.owner_service = $1
      AND (
        (status = 'pending' AND available_at <= CURRENT_TIMESTAMP)
        OR (smtp_generated_task_outbox.status = 'publishing' AND smtp_generated_task_outbox.locked_at < sqlc.arg(stale_before))
      )
    ORDER BY available_at, created_at, id
    FOR UPDATE SKIP LOCKED
    LIMIT 1
)
UPDATE smtp_generated_task_outbox AS outbox
SET status = 'publishing',
    attempt_count = outbox.attempt_count + 1,
    locked_at = CURRENT_TIMESTAMP,
    updated_at = CURRENT_TIMESTAMP,
    last_error = NULL
FROM candidate
WHERE outbox.id = candidate.id
RETURNING outbox.*;

-- name: CompleteGeneratedTaskOutbox :execrows
UPDATE smtp_generated_task_outbox
SET status = 'published',
    published_at = CURRENT_TIMESTAMP,
    locked_at = NULL,
    updated_at = CURRENT_TIMESTAMP,
    last_error = NULL
WHERE id = $1
  AND status = 'publishing'
  AND attempt_count = $2;

-- name: RetryGeneratedTaskOutbox :execrows
UPDATE smtp_generated_task_outbox
SET status = CASE WHEN sqlc.arg(dead_letter)::boolean THEN 'dead_letter' ELSE 'pending' END,
    available_at = sqlc.arg(available_at),
    locked_at = NULL,
    updated_at = CURRENT_TIMESTAMP,
    last_error = LEFT(sqlc.arg(last_error), 1000)
WHERE id = sqlc.arg(id)
  AND status = 'publishing'
  AND attempt_count = sqlc.arg(attempt_count);

-- name: DeleteFinishedGeneratedTaskOutbox :execrows
DELETE FROM smtp_generated_task_outbox
WHERE id IN (
    SELECT finished.id
    FROM smtp_generated_task_outbox AS finished
    WHERE finished.owner_service = sqlc.arg(owner_service)
      AND finished.status = 'published'
      AND finished.updated_at < sqlc.arg(older_than)
    ORDER BY finished.updated_at
    LIMIT sqlc.arg(batch_limit)
);

-- name: ListMTARecipientOutcomesByTenant :many
SELECT *
FROM mta_recipient_outcomes
WHERE tenant_id = $1
  AND (sqlc.narg(listener_id)::uuid IS NULL OR listener_id = sqlc.narg(listener_id))
  AND (
    sqlc.narg(before_created_at)::timestamptz IS NULL
    OR (created_at, id) < (sqlc.narg(before_created_at), sqlc.narg(before_id)::uuid)
  )
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_size);

-- name: GeneratedTaskOutboxBacklog :one
-- The owner's undispatched rows and the age of the oldest, through the claim index.
SELECT
    count(*)::bigint AS pending,
    COALESCE(EXTRACT(EPOCH FROM (CURRENT_TIMESTAMP - min(created_at))), 0)::double precision AS oldest_age_seconds
FROM smtp_generated_task_outbox
WHERE owner_service = $1
  AND status IN ('pending', 'publishing');
