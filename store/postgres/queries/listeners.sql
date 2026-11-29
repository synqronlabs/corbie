-- name: CreateListener :one
INSERT INTO listeners (
	tenant_id,
	display_name,
	listener_type,
	stream_type,
	rspamd_scanning_enabled
)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetListener :one
SELECT * FROM listeners
WHERE id = $1;

-- name: GetListenerByTenant :one
SELECT * FROM listeners
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id');

-- name: GetListenerNotificationsEnabled :one
SELECT notifications_enabled
FROM listeners
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id');

-- name: ListListenersByTenant :many
SELECT * FROM listeners
WHERE tenant_id = $1
ORDER BY lower(display_name), id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListListenersByTenantV2 :many
SELECT * FROM listeners
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(display_name) > lower(sqlc.arg('after_display_name')::text)
      OR (
          lower(display_name) = lower(sqlc.arg('after_display_name')::text)
          AND id > sqlc.arg('after_id')::uuid
      )
  )
ORDER BY lower(display_name), id
LIMIT sqlc.arg('limit');

-- name: ListFilteredListenersByTenant :many
SELECT * FROM listeners
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      sqlc.narg('search_pattern')::text IS NULL
      OR lower(display_name || ' ' || id::text)
          LIKE sqlc.narg('search_pattern')::text ESCAPE '\'
  )
  AND (
      sqlc.narg('listener_type')::text IS NULL
      OR listener_type = sqlc.narg('listener_type')::text
  )
  AND (
      sqlc.narg('stream_type')::text IS NULL
      OR stream_type = sqlc.narg('stream_type')::text
  )
  AND (
      sqlc.narg('rspamd_scanning_enabled')::boolean IS NULL
      OR rspamd_scanning_enabled = sqlc.narg('rspamd_scanning_enabled')::boolean
  )
ORDER BY lower(display_name), id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListFilteredListenersByTenantV2 :many
SELECT * FROM listeners
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      sqlc.narg('search_pattern')::text IS NULL
      OR lower(display_name || ' ' || id::text)
          LIKE sqlc.narg('search_pattern')::text ESCAPE '\'
  )
  AND (
      sqlc.narg('listener_type')::text IS NULL
      OR listener_type = sqlc.narg('listener_type')::text
  )
  AND (
      sqlc.narg('stream_type')::text IS NULL
      OR stream_type = sqlc.narg('stream_type')::text
  )
  AND (
      sqlc.narg('rspamd_scanning_enabled')::boolean IS NULL
      OR rspamd_scanning_enabled = sqlc.narg('rspamd_scanning_enabled')::boolean
  )
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(display_name) > lower(sqlc.arg('after_display_name')::text)
      OR (
          lower(display_name) = lower(sqlc.arg('after_display_name')::text)
          AND id > sqlc.arg('after_id')::uuid
      )
  )
ORDER BY lower(display_name), id
LIMIT sqlc.arg('limit');

-- name: LockTenantForListenerCreate :one
SELECT id
FROM tenants
WHERE id = $1
FOR UPDATE;

-- name: SetListenerDisplayName :one
UPDATE listeners
SET display_name = $2
WHERE id = $1
RETURNING *;

-- name: SetListenerDisplayNameByTenant :one
UPDATE listeners
SET display_name = sqlc.arg('display_name')
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: SetListenerScriptBodyAccessByTenant :one
UPDATE listeners
SET script_body_access = sqlc.arg('script_body_access')
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
  AND listener_type = 'mta'
RETURNING *;

-- name: SetListenerRspamdScanning :one
UPDATE listeners
SET rspamd_scanning_enabled = $2
WHERE id = $1
RETURNING *;

-- name: SetListenerRspamdScanningByTenant :one
UPDATE listeners
SET rspamd_scanning_enabled = sqlc.arg('rspamd_scanning_enabled')
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: SetListenerNotificationsByTenant :one
UPDATE listeners
SET notifications_enabled = sqlc.arg('notifications_enabled')
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: DeleteListener :exec
DELETE FROM listeners
WHERE id = $1;

-- name: DeleteListenerByTenant :execrows
DELETE FROM listeners
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id');
