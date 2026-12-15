-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: GetSMTPRelay :one
SELECT * FROM smtp_relays
WHERE id = $1;

-- name: GetSMTPRelayByTenant :one
SELECT * FROM smtp_relays
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id');

-- name: GetSMTPRelayByTenantForUpdate :one
SELECT * FROM smtp_relays
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
FOR UPDATE;

-- name: LockTenantForSMTPRelayCreate :one
SELECT id FROM tenants WHERE id = $1 FOR UPDATE;

-- name: GetSMTPRelayByRef :one
-- Hot path: used by listeners and workers to resolve relay_ref.
SELECT * FROM smtp_relays
WHERE tenant_id = $1 AND relay_ref = $2;

-- name: ListSMTPRelaysByTenant :many
SELECT * FROM smtp_relays
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(display_name) > lower(sqlc.arg('after_display_name')::text)
      OR (lower(display_name) = lower(sqlc.arg('after_display_name')::text) AND id > sqlc.arg('after_id')::uuid)
  )
ORDER BY lower(display_name), id
LIMIT sqlc.arg('limit');

-- name: ListSMTPRelaysByTenantReverse :many
SELECT * FROM smtp_relays
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(display_name) < lower(sqlc.arg('before_display_name')::text)
      OR (lower(display_name) = lower(sqlc.arg('before_display_name')::text) AND id < sqlc.arg('before_id')::uuid)
  )
ORDER BY lower(display_name) DESC, id DESC
LIMIT sqlc.arg('limit');

-- name: CreateSMTPRelay :one
-- The configuration is stored as the client wrote it; the row is not ready until its credentials
-- are written.
INSERT INTO smtp_relays (
    id, tenant_id, relay_ref, display_name, vault_path, is_active, secret_present,
    host, port, username, password_length, config_vault_path
)
VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('relay_ref'), sqlc.arg('display_name'), sqlc.arg('vault_path'), FALSE, FALSE,
    sqlc.arg('host')::text, sqlc.arg('port')::integer, sqlc.arg('username')::text, sqlc.arg('password_length')::integer,
    sqlc.arg('vault_path')
)
RETURNING *;

-- name: UpdateSMTPRelay :one
UPDATE smtp_relays
SET display_name = $2,
    vault_path = $3
WHERE id = $1
RETURNING *;

-- name: UpdateSMTPRelayByTenant :one
UPDATE smtp_relays
SET display_name = sqlc.arg('display_name'), vault_path = sqlc.arg('vault_path')
    , secret_present = TRUE, secret_updated_at = CURRENT_TIMESTAMP
    , host = sqlc.arg('host')::text, port = sqlc.arg('port')::integer
    , username = sqlc.arg('username')::text, password_length = sqlc.arg('password_length')::integer
    , config_vault_path = sqlc.arg('vault_path')
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: MarkSMTPRelaySecretReady :one
-- The configuration written with the staged credentials now describes the stored ones.
UPDATE smtp_relays
SET vault_path = sqlc.arg('vault_path'),
    config_vault_path = CASE WHEN host IS NULL THEN NULL ELSE sqlc.arg('vault_path') END,
    secret_present = TRUE,
    secret_updated_at = CURRENT_TIMESTAMP,
    is_active = TRUE
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: SetSMTPRelayActive :one
UPDATE smtp_relays
SET is_active = $2
WHERE id = $1
RETURNING *;

-- name: SetSMTPRelayActiveByTenant :one
UPDATE smtp_relays
SET is_active = sqlc.arg('is_active'),
    secret_present = TRUE,
    secret_updated_at = COALESCE(secret_updated_at, CURRENT_TIMESTAMP)
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: DeleteSMTPRelay :exec
DELETE FROM smtp_relays
WHERE id = $1;

-- name: DeleteSMTPRelayByTenant :one
DELETE FROM smtp_relays
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: ListSMTPRelaysMissingConfig :many
-- Rows whose configuration is not that of their credentials, for the backfill: rows created before
-- the configuration was kept in Postgres, and rows whose credentials an older image replaced. The
-- backfill pages through them after after_id, so a row it cannot fill does not hold back the rest.
SELECT id, tenant_id, vault_path FROM smtp_relays
WHERE config_vault_path IS DISTINCT FROM vault_path AND secret_present
  AND id > sqlc.arg('after_id')::uuid
ORDER BY id
LIMIT sqlc.arg('limit');

-- name: BackfillSMTPRelayConfig :execrows
-- Copies the configuration read from the credentials version the row still holds; a row that has
-- moved on or was filled meanwhile is left alone.
UPDATE smtp_relays
SET host = sqlc.arg('host')::text, port = sqlc.arg('port')::integer,
    username = sqlc.arg('username')::text, password_length = sqlc.arg('password_length')::integer,
    config_vault_path = vault_path
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
  AND vault_path = sqlc.arg('vault_path') AND config_vault_path IS DISTINCT FROM vault_path;
