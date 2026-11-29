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
ORDER BY added_at DESC, email_address DESC
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListGlobalSuppressionsV2 :many
SELECT * FROM global_suppression_list
WHERE NOT sqlc.arg('has_cursor')::boolean
   OR added_at < sqlc.arg('after_added_at')::timestamptz
   OR (added_at = sqlc.arg('after_added_at')::timestamptz AND email_address < sqlc.arg('after_email_address')::text)
ORDER BY added_at DESC, email_address DESC
LIMIT sqlc.arg('limit');

-- name: UpdateGlobalSuppressionV2 :one
UPDATE global_suppression_list
SET reason = sqlc.narg('reason')::text, updated_at = CURRENT_TIMESTAMP
WHERE canonical_email_address = sqlc.arg('canonical_email_address')::text
RETURNING *;

-- name: DeleteGlobalSuppressionV2 :one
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
SELECT * FROM tenant_suppression_list
WHERE tenant_id = $1
ORDER BY added_at DESC, email_address DESC
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListFilteredTenantSuppressions :many
SELECT * FROM tenant_suppression_list
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      sqlc.narg('search_pattern')::text IS NULL
      OR lower(email_address) LIKE sqlc.narg('search_pattern')::text ESCAPE '\'
  )
  AND (sqlc.narg('reason')::text IS NULL OR reason = sqlc.narg('reason')::text)
ORDER BY added_at DESC, email_address DESC
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListTenantSuppressionsV2 :many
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

-- name: ListTenantSuppressionsV2Reverse :many
SELECT * FROM tenant_suppression_list
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR added_at > sqlc.arg('before_added_at')::timestamptz
      OR (added_at = sqlc.arg('before_added_at')::timestamptz AND email_address > sqlc.arg('before_email_address')::text)
  )
ORDER BY added_at ASC, email_address ASC
LIMIT sqlc.arg('limit');

-- name: ListFilteredTenantSuppressionsV2 :many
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

-- name: ListFilteredTenantSuppressionsV2Reverse :many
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

-- name: LockTenantForSuppressionCreate :one
SELECT id
FROM tenants
WHERE id = $1
FOR UPDATE;

-- name: UpdateTenantSuppressionV2 :one
UPDATE tenant_suppression_list
SET reason = sqlc.narg('reason')::text,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND canonical_email_address = sqlc.arg('canonical_email_address')::text
  AND source IS NULL
RETURNING *;

-- name: DeleteTenantSuppressionV2 :one
DELETE FROM tenant_suppression_list
WHERE tenant_id = sqlc.arg('tenant_id')
  AND canonical_email_address = sqlc.arg('canonical_email_address')::text
  AND source IS NULL
RETURNING *;

-- name: DeleteTenantSuppression :one
DELETE FROM tenant_suppression_list
WHERE tenant_id = $1
  AND canonical_email_address = $2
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
