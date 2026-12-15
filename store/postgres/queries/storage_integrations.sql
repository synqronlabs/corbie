-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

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
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(display_name) > lower(sqlc.arg('after_display_name')::text)
      OR (lower(display_name) = lower(sqlc.arg('after_display_name')::text) AND id > sqlc.arg('after_id')::uuid)
  )
ORDER BY lower(display_name), id
LIMIT sqlc.arg('limit');

-- name: ListStorageIntegrationsByTenantReverse :many
SELECT * FROM storage_integrations
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(display_name) < lower(sqlc.arg('before_display_name')::text)
      OR (lower(display_name) = lower(sqlc.arg('before_display_name')::text) AND id < sqlc.arg('before_id')::uuid)
  )
ORDER BY lower(display_name) DESC, id DESC
LIMIT sqlc.arg('limit');

-- name: CreateStorageIntegration :one
-- The configuration is stored as the client wrote it; the row is not ready until its credentials
-- are written.
INSERT INTO storage_integrations (
    id, tenant_id, storage_ref, display_name, vault_path, is_active, secret_present,
    bucket_name, region, endpoint_url, force_path_style, access_key, secret_key_length, config_vault_path
)
VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('storage_ref'), sqlc.arg('display_name'), sqlc.arg('vault_path'), FALSE, FALSE,
    sqlc.arg('bucket_name')::text, sqlc.arg('region')::text, sqlc.arg('endpoint_url')::text,
    sqlc.arg('force_path_style')::boolean, sqlc.arg('access_key')::text, sqlc.arg('secret_key_length')::integer,
    sqlc.arg('vault_path')
)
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
    , bucket_name = sqlc.arg('bucket_name')::text, region = sqlc.arg('region')::text
    , endpoint_url = sqlc.arg('endpoint_url')::text, force_path_style = sqlc.arg('force_path_style')::boolean
    , access_key = sqlc.arg('access_key')::text, secret_key_length = sqlc.arg('secret_key_length')::integer
    , config_vault_path = sqlc.arg('vault_path')
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: MarkStorageIntegrationSecretReady :one
-- The configuration written with the staged credentials now describes the stored ones.
UPDATE storage_integrations
SET vault_path = sqlc.arg('vault_path'),
    config_vault_path = CASE WHEN bucket_name IS NULL THEN NULL ELSE sqlc.arg('vault_path') END,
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

-- name: ListStorageIntegrationsMissingConfig :many
-- Rows whose configuration is not that of their credentials, for the backfill: rows created before
-- the configuration was kept in Postgres, and rows whose credentials an older image replaced. The
-- backfill pages through them after after_id, so a row it cannot fill does not hold back the rest.
SELECT id, tenant_id, vault_path FROM storage_integrations
WHERE config_vault_path IS DISTINCT FROM vault_path AND secret_present
  AND id > sqlc.arg('after_id')::uuid
ORDER BY id
LIMIT sqlc.arg('limit');

-- name: BackfillStorageIntegrationConfig :execrows
-- Copies the configuration read from the credentials version the row still holds; a row that has
-- moved on or was filled meanwhile is left alone.
UPDATE storage_integrations
SET bucket_name = sqlc.arg('bucket_name')::text, region = sqlc.arg('region')::text,
    endpoint_url = sqlc.arg('endpoint_url')::text, force_path_style = sqlc.arg('force_path_style')::boolean,
    access_key = sqlc.arg('access_key')::text, secret_key_length = sqlc.arg('secret_key_length')::integer,
    config_vault_path = vault_path
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
  AND vault_path = sqlc.arg('vault_path') AND config_vault_path IS DISTINCT FROM vault_path;
