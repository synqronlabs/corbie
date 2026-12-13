-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: UpsertGlobalSuppression :one
INSERT INTO global_suppression_list (email_address, canonical_email_address, reason)
VALUES ($1, $2, $3)
ON CONFLICT (canonical_email_address) DO UPDATE SET
    reason = EXCLUDED.reason,
    updated_at = CURRENT_TIMESTAMP
RETURNING *;

-- name: CreateGlobalSuppression :one
INSERT INTO global_suppression_list (email_address, canonical_email_address, reason)
VALUES (lower(sqlc.arg('email_address')::text), sqlc.arg('canonical_email_address')::text, sqlc.narg('reason')::text)
RETURNING *;

-- name: GetGlobalSuppression :one
SELECT * FROM global_suppression_list
WHERE canonical_email_address = $1;

-- name: ListGlobalSuppressions :many
SELECT * FROM global_suppression_list
WHERE NOT sqlc.arg('has_cursor')::boolean
   OR added_at < sqlc.arg('after_added_at')::timestamptz
   OR (added_at = sqlc.arg('after_added_at')::timestamptz AND email_address < sqlc.arg('after_email_address')::text)
ORDER BY added_at DESC, email_address DESC
LIMIT sqlc.arg('limit');

-- name: UpdateGlobalSuppression :one
UPDATE global_suppression_list
SET reason = sqlc.narg('reason')::text, updated_at = CURRENT_TIMESTAMP
WHERE canonical_email_address = sqlc.arg('canonical_email_address')::text
RETURNING *;

-- name: DeleteGlobalSuppression :one
DELETE FROM global_suppression_list
WHERE canonical_email_address = sqlc.arg('canonical_email_address')::text
RETURNING *;

-- name: UpsertTenantSuppression :one
INSERT INTO tenant_suppression_list (tenant_id, email_address, canonical_email_address, reason)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, canonical_email_address) DO UPDATE SET
    reason = EXCLUDED.reason,
    updated_at = CURRENT_TIMESTAMP
WHERE tenant_suppression_list.source IS NULL
RETURNING *;

-- name: CreateManualTenantSuppression :one
INSERT INTO tenant_suppression_list (tenant_id, email_address, canonical_email_address, reason)
VALUES (
    sqlc.arg('tenant_id'),
    lower(sqlc.arg('email_address')::text),
    sqlc.arg('canonical_email_address')::text,
    sqlc.narg('reason')::text
)
RETURNING *;

-- name: GetTenantSuppression :one
SELECT * FROM tenant_suppression_list
WHERE tenant_id = $1 AND canonical_email_address = $2;

-- name: ListTenantSuppressions :many
SELECT *
FROM tenant_suppression_list
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR added_at < sqlc.arg('after_added_at')::timestamptz
      OR (
          added_at = sqlc.arg('after_added_at')::timestamptz
          AND email_address < sqlc.arg('after_email_address')::text
      )
  )
ORDER BY added_at DESC, email_address DESC
LIMIT sqlc.arg('limit');

-- name: ListTenantSuppressionsReverse :many
SELECT * FROM tenant_suppression_list
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR added_at > sqlc.arg('before_added_at')::timestamptz
      OR (added_at = sqlc.arg('before_added_at')::timestamptz AND email_address > sqlc.arg('before_email_address')::text)
  )
ORDER BY added_at ASC, email_address ASC
LIMIT sqlc.arg('limit');

-- name: ListFilteredTenantSuppressions :many
SELECT *
FROM tenant_suppression_list
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      sqlc.narg('search_pattern')::text IS NULL
      OR lower(email_address) LIKE sqlc.narg('search_pattern')::text ESCAPE '\'
  )
  AND (
      sqlc.narg('reason')::text IS NULL
      OR reason = sqlc.narg('reason')::text
  )
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR added_at < sqlc.arg('after_added_at')::timestamptz
      OR (
          added_at = sqlc.arg('after_added_at')::timestamptz
          AND email_address < sqlc.arg('after_email_address')::text
      )
  )
ORDER BY added_at DESC, email_address DESC
LIMIT sqlc.arg('limit');

-- name: ListFilteredTenantSuppressionsReverse :many
SELECT * FROM tenant_suppression_list
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('search_pattern')::text IS NULL OR lower(email_address) LIKE sqlc.narg('search_pattern')::text ESCAPE '\')
  AND (sqlc.narg('reason')::text IS NULL OR reason = sqlc.narg('reason')::text)
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR added_at > sqlc.arg('before_added_at')::timestamptz
      OR (added_at = sqlc.arg('before_added_at')::timestamptz AND email_address > sqlc.arg('before_email_address')::text)
  )
ORDER BY added_at ASC, email_address ASC
LIMIT sqlc.arg('limit');

-- name: ListAllGlobalSuppressions :many
-- The suppression journal's desired state for the global bucket. It reads every entry, so the
-- bucket converges when a delete's publish was missed.
SELECT canonical_email_address, reason, added_at, feedback_count
FROM global_suppression_list
ORDER BY canonical_email_address;

-- name: ListAllTenantSuppressions :many
-- The suppression journal's desired state for each workspace's bucket.
SELECT tenant_id, canonical_email_address, reason, added_at, feedback_count
FROM tenant_suppression_list
ORDER BY tenant_id, canonical_email_address;

-- name: LockTenantForSuppressionCreate :one
SELECT id
FROM tenants
WHERE id = $1
FOR UPDATE;

-- name: ListSuppressedRecipients :many
-- The accept path's batch check: every tenant or global suppression among these canonical
-- recipients. The caller treats a global match as the stronger one when both lists contain it.
SELECT canonical_email_address, reason, feedback_count, 'tenant'::text AS scope
FROM tenant_suppression_list
WHERE tenant_id = sqlc.arg('tenant_id')
  AND canonical_email_address = ANY(sqlc.arg('canonical_email_addresses')::text[])
UNION ALL
SELECT canonical_email_address, reason, feedback_count, 'global'::text AS scope
FROM global_suppression_list
WHERE canonical_email_address = ANY(sqlc.arg('canonical_email_addresses')::text[]);

-- name: UpdateTenantSuppression :one
UPDATE tenant_suppression_list
SET reason = sqlc.narg('reason')::text,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND canonical_email_address = sqlc.arg('canonical_email_address')::text
  AND source IS NULL
RETURNING *;

-- name: DeleteTenantSuppression :one
DELETE FROM tenant_suppression_list
WHERE tenant_id = sqlc.arg('tenant_id')
  AND canonical_email_address = sqlc.arg('canonical_email_address')::text
  AND source IS NULL
RETURNING *;

-- name: ApplyTenantSuppressionFromFeedback :one
INSERT INTO tenant_suppression_list (
    tenant_id,
    email_address,
    canonical_email_address,
    reason,
    source,
    source_event_id,
    feedback_count,
    last_feedback_at,
    updated_at
) VALUES (
    $1,
    $2,
    $3,
    $4,
    $5,
    $6,
    1,
    $7,
    CURRENT_TIMESTAMP
)
ON CONFLICT (tenant_id, canonical_email_address) DO UPDATE SET
    reason = EXCLUDED.reason,
    source = EXCLUDED.source,
    source_event_id = EXCLUDED.source_event_id,
    feedback_count = tenant_suppression_list.feedback_count + 1,
    last_feedback_at = GREATEST(
        COALESCE(tenant_suppression_list.last_feedback_at, EXCLUDED.last_feedback_at),
        EXCLUDED.last_feedback_at
    ),
    updated_at = CURRENT_TIMESTAMP
RETURNING *;

-- name: ApplyGlobalSuppressionFromFeedback :one
INSERT INTO global_suppression_list (
    email_address,
    canonical_email_address,
    reason,
    source,
    source_event_id,
    feedback_count,
    last_feedback_at,
    updated_at
) VALUES (
    $1,
    $2,
    $3,
    $4,
    $5,
    $6,
    $7,
    CURRENT_TIMESTAMP
)
ON CONFLICT (canonical_email_address) DO UPDATE SET
    reason = EXCLUDED.reason,
    source = EXCLUDED.source,
    source_event_id = EXCLUDED.source_event_id,
    feedback_count = GREATEST(global_suppression_list.feedback_count, EXCLUDED.feedback_count),
    last_feedback_at = GREATEST(
        COALESCE(global_suppression_list.last_feedback_at, EXCLUDED.last_feedback_at),
        EXCLUDED.last_feedback_at
    ),
    updated_at = CURRENT_TIMESTAMP
RETURNING *;
