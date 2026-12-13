-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: CreateAuditLog :one
-- Copied from mxRaven's control_plane_identity.sql, the only file that held it.
INSERT INTO audit_log (
    tenant_id,
    actor_id,
    actor_kind,
    action,
    resource_type,
    resource_id,
    status,
    details
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: ListAuditLogByTenant :many
SELECT *
FROM audit_log
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR created_at < sqlc.arg('after_created_at')::timestamptz
      OR (created_at = sqlc.arg('after_created_at')::timestamptz AND id < sqlc.arg('after_id')::uuid)
  )
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('limit');

-- name: ListFilteredAuditLogByTenant :many
SELECT *
FROM audit_log
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('search_pattern')::text IS NULL OR lower(actor_id || ' ' || action || ' ' || resource_type || ' ' || coalesce(resource_id, '')) LIKE sqlc.narg('search_pattern')::text ESCAPE '\')
  AND (sqlc.narg('actor_kind')::text IS NULL OR actor_kind = sqlc.narg('actor_kind')::text)
  AND (sqlc.narg('actor_id')::text IS NULL OR actor_id = sqlc.narg('actor_id')::text)
  AND (sqlc.narg('action')::text IS NULL OR action = sqlc.narg('action')::text)
  AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type')::text)
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status')::text)
  AND (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR created_at < sqlc.arg('after_created_at')::timestamptz
      OR (created_at = sqlc.arg('after_created_at')::timestamptz AND id < sqlc.arg('after_id')::uuid)
  )
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('limit');

-- name: ListAuditLogByTenantReverse :many
SELECT *
FROM audit_log
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR created_at > sqlc.arg('before_created_at')::timestamptz
      OR (created_at = sqlc.arg('before_created_at')::timestamptz AND id > sqlc.arg('before_id')::uuid)
  )
ORDER BY created_at ASC, id ASC
LIMIT sqlc.arg('limit');

-- name: ListFilteredAuditLogByTenantReverse :many
SELECT *
FROM audit_log
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('search_pattern')::text IS NULL OR lower(actor_id || ' ' || action || ' ' || resource_type || ' ' || coalesce(resource_id, '')) LIKE sqlc.narg('search_pattern')::text ESCAPE '\')
  AND (sqlc.narg('actor_kind')::text IS NULL OR actor_kind = sqlc.narg('actor_kind')::text)
  AND (sqlc.narg('actor_id')::text IS NULL OR actor_id = sqlc.narg('actor_id')::text)
  AND (sqlc.narg('action')::text IS NULL OR action = sqlc.narg('action')::text)
  AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type')::text)
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status')::text)
  AND (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR created_at > sqlc.arg('before_created_at')::timestamptz
      OR (created_at = sqlc.arg('before_created_at')::timestamptz AND id > sqlc.arg('before_id')::uuid)
  )
ORDER BY created_at ASC, id ASC
LIMIT sqlc.arg('limit');
