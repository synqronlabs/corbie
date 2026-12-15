-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: CreateWebhookEndpoint :one
INSERT INTO webhook_endpoints (id, tenant_id, webhook_ref, display_name, target_url, signing_kid, vault_path, is_active, secret_present)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('webhook_ref'), sqlc.arg('display_name'), sqlc.arg('target_url'), sqlc.arg('signing_kid'), sqlc.arg('vault_path'), FALSE, FALSE)
RETURNING *;

-- name: LockTenantForWebhookEndpointCreate :one
SELECT id FROM tenants WHERE id = $1 FOR UPDATE;

-- name: GetWebhookEndpoint :one
SELECT * FROM webhook_endpoints WHERE id = $1;

-- name: GetWebhookEndpointByTenant :one
SELECT * FROM webhook_endpoints WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id');

-- name: GetWebhookEndpointByTenantForUpdate :one
SELECT * FROM webhook_endpoints
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
FOR UPDATE;

-- name: GetWebhookEndpointByRef :one
SELECT * FROM webhook_endpoints WHERE tenant_id = $1 AND webhook_ref = $2;

-- name: ListWebhookEndpointsByTenant :many
SELECT * FROM webhook_endpoints
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR created_at < sqlc.arg('after_created_at')::timestamptz
      OR (created_at = sqlc.arg('after_created_at')::timestamptz AND id < sqlc.arg('after_id')::uuid)
  )
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('limit');

-- name: ListWebhookEndpointsByTenantReverse :many
SELECT * FROM webhook_endpoints
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR created_at > sqlc.arg('before_created_at')::timestamptz
      OR (created_at = sqlc.arg('before_created_at')::timestamptz AND id > sqlc.arg('before_id')::uuid)
  )
ORDER BY created_at ASC, id ASC
LIMIT sqlc.arg('limit');

-- name: UpdateWebhookEndpoint :one
UPDATE webhook_endpoints
SET display_name = $2, target_url = $3, updated_at = CURRENT_TIMESTAMP
WHERE id = $1
RETURNING *;

-- name: UpdateWebhookEndpointByTenant :one
UPDATE webhook_endpoints
SET display_name = sqlc.arg('display_name'), target_url = sqlc.arg('target_url'), updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: RotateWebhookEndpointSecret :one
UPDATE webhook_endpoints
SET signing_kid = $2, updated_at = CURRENT_TIMESTAMP
WHERE id = $1
RETURNING *;

-- name: RotateWebhookEndpointSecretByTenant :one
UPDATE webhook_endpoints
SET signing_kid = sqlc.arg('signing_kid'), vault_path = sqlc.arg('vault_path'),
    secret_present = TRUE, secret_updated_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: MarkWebhookEndpointSecretReady :one
UPDATE webhook_endpoints
SET vault_path = sqlc.arg('vault_path'),
    secret_present = TRUE,
    secret_updated_at = CURRENT_TIMESTAMP,
    is_active = TRUE,
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: SetWebhookEndpointCredentialByTenant :one
UPDATE webhook_endpoints
SET credential_header = sqlc.arg('credential_header'),
    credential_vault_path = sqlc.arg('credential_vault_path'),
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: ClearWebhookEndpointCredentialByTenant :one
UPDATE webhook_endpoints
SET credential_header = NULL, credential_vault_path = NULL, updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: SetWebhookEndpointActive :one
UPDATE webhook_endpoints
SET is_active = $2, updated_at = CURRENT_TIMESTAMP
WHERE id = $1
RETURNING *;

-- name: SetWebhookEndpointActiveByTenant :one
UPDATE webhook_endpoints
SET is_active = sqlc.arg('is_active'), secret_present = TRUE,
    secret_updated_at = COALESCE(secret_updated_at, CURRENT_TIMESTAMP), updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: CountWebhookEndpointReferences :one
-- Published routing scripts that declare the endpoint, and webhook subscriptions that deliver to it.
SELECT ((
    SELECT COUNT(*)
    FROM listener_script_dependencies AS d
    WHERE d.tenant_id = sqlc.arg('tenant_id')
      AND d.kind = 'endpoint'
      AND d.ref = sqlc.arg('webhook_ref')::text
) + (
    SELECT COUNT(*)
    FROM webhook_subscriptions AS s
    JOIN webhook_endpoints AS w
      ON w.tenant_id = s.tenant_id AND w.id = s.webhook_endpoint_id
    WHERE w.tenant_id = sqlc.arg('tenant_id')
      AND w.webhook_ref = sqlc.arg('webhook_ref')::text
))::bigint;

-- name: DeleteWebhookEndpoint :exec
DELETE FROM webhook_endpoints WHERE id = $1;

-- name: DeleteWebhookEndpointByTenant :one
DELETE FROM webhook_endpoints
WHERE id = sqlc.arg('id') AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;
