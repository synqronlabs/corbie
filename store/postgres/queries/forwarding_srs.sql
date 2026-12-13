-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: UpsertForwardingSRSRef :one
WITH expired AS (
    DELETE FROM forwarding_srs_refs
    WHERE token_hash IN (
        SELECT token_hash
        FROM forwarding_srs_refs
        WHERE expires_at <= CURRENT_TIMESTAMP
        ORDER BY expires_at
        LIMIT 100
    )
)
INSERT INTO forwarding_srs_refs (
    token_hash,
    tenant_id,
    listener_id,
    task_id,
    stream_type,
    original_mail_from,
    srs_address,
    forward_recipient,
    external_dsn_allowed,
    dsn_auth_method,
	message_ref,
    expires_at
) VALUES (
    $1,
    $2,
    $3,
    $4,
    $5,
    $6,
    $7,
    $8,
    $9,
    $10,
	$11,
	$12
)
ON CONFLICT (token_hash) DO UPDATE SET
    expires_at = GREATEST(forwarding_srs_refs.expires_at, EXCLUDED.expires_at)
WHERE forwarding_srs_refs.tenant_id = EXCLUDED.tenant_id
  AND forwarding_srs_refs.listener_id = EXCLUDED.listener_id
  AND forwarding_srs_refs.task_id = EXCLUDED.task_id
  AND forwarding_srs_refs.original_mail_from = EXCLUDED.original_mail_from
  AND forwarding_srs_refs.srs_address = EXCLUDED.srs_address
  AND forwarding_srs_refs.forward_recipient = EXCLUDED.forward_recipient
  AND forwarding_srs_refs.external_dsn_allowed = EXCLUDED.external_dsn_allowed
  AND forwarding_srs_refs.dsn_auth_method = EXCLUDED.dsn_auth_method
  AND forwarding_srs_refs.message_ref = EXCLUDED.message_ref
RETURNING *;

-- name: GetForwardingSRSRefByTokenHash :one
SELECT *
FROM forwarding_srs_refs
WHERE token_hash = $1
  AND expires_at > CURRENT_TIMESTAMP;

-- name: DeleteExpiredForwardingSRSRefs :execrows
DELETE FROM forwarding_srs_refs
WHERE token_hash IN (
    SELECT token_hash
    FROM forwarding_srs_refs
    WHERE expires_at <= CURRENT_TIMESTAMP
    ORDER BY expires_at
    LIMIT sqlc.arg(batch_limit)
);
