-- name: CreateStorageIntegration :one
INSERT INTO storage_integrations (tenant_id, storage_ref, display_name, vault_path)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetStorageIntegration :one
SELECT * FROM storage_integrations
WHERE id = $1;

-- name: GetStorageIntegrationByTenant :one
SELECT * FROM storage_integrations
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id');

-- name: GetStorageIntegrationByTenantForUpdate :one
SELECT * FROM storage_integrations
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
FOR UPDATE;

-- name: LockTenantForStorageIntegrationCreate :one
SELECT id FROM tenants WHERE id = $1 FOR UPDATE;

-- name: GetStorageIntegrationByRef :one
-- Hot path: used by listeners and workers to resolve storage_ref.
SELECT * FROM storage_integrations
WHERE tenant_id = $1 AND storage_ref = $2;

-- name: ListStorageIntegrationsByTenant :many
SELECT * FROM storage_integrations
WHERE tenant_id = $1
ORDER BY id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListStorageIntegrationsByTenantV2 :many
SELECT * FROM storage_integrations
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(display_name) > lower(sqlc.arg('after_display_name')::text)
      OR (lower(display_name) = lower(sqlc.arg('after_display_name')::text) AND id > sqlc.arg('after_id')::uuid)
  )
ORDER BY lower(display_name), id
LIMIT sqlc.arg('limit');

-- name: ListStorageIntegrationsByTenantV2Reverse :many
SELECT * FROM storage_integrations
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(display_name) < lower(sqlc.arg('before_display_name')::text)
      OR (lower(display_name) = lower(sqlc.arg('before_display_name')::text) AND id < sqlc.arg('before_id')::uuid)
  )
ORDER BY lower(display_name) DESC, id DESC
LIMIT sqlc.arg('limit');

-- name: CreateStorageIntegrationV2 :one
INSERT INTO storage_integrations (id, tenant_id, storage_ref, display_name, vault_path, is_active, secret_present)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('storage_ref'), sqlc.arg('display_name'), sqlc.arg('vault_path'), FALSE, FALSE)
RETURNING *;

-- name: UpdateStorageIntegration :one
UPDATE storage_integrations
SET display_name = $2,
    vault_path = $3
WHERE id = $1
RETURNING *;

-- name: UpdateStorageIntegrationByTenant :one
UPDATE storage_integrations
SET display_name = sqlc.arg('display_name'), vault_path = sqlc.arg('vault_path')
    , secret_present = TRUE, secret_updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: MarkStorageIntegrationSecretReady :one
UPDATE storage_integrations
SET vault_path = sqlc.arg('vault_path'),
    secret_present = TRUE,
    secret_updated_at = CURRENT_TIMESTAMP,
    is_active = TRUE
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: SetStorageIntegrationActive :one
UPDATE storage_integrations
SET is_active = $2
WHERE id = $1
RETURNING *;

-- name: SetStorageIntegrationActiveByTenant :one
UPDATE storage_integrations
SET is_active = sqlc.arg('is_active'),
    secret_present = TRUE,
    secret_updated_at = COALESCE(secret_updated_at, CURRENT_TIMESTAMP)
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: DeleteStorageIntegration :exec
DELETE FROM storage_integrations
WHERE id = $1;

-- name: DeleteStorageIntegrationByTenant :one
DELETE FROM storage_integrations
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;
