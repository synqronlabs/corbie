-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- Queries for connected apps: operator-registered clients, the device
-- authorization handshake, installations approved by a workspace member, and
-- the token pairs issued to an installation (docs/concepts/identity/connected-applications.md).

-- name: CreateAppClient :one
INSERT INTO app_clients (client_id, display_name, homepage_url, scopes)
VALUES (sqlc.arg('client_id'), sqlc.arg('display_name'), sqlc.arg('homepage_url'), sqlc.arg('scopes'))
RETURNING *;

-- name: GetAppClientByClientID :one
SELECT * FROM app_clients
WHERE client_id = sqlc.arg('client_id');

-- name: ListAppClients :many
SELECT * FROM app_clients
ORDER BY created_at DESC, id DESC;

-- name: SuspendAppClient :execrows
-- A suspended client cannot start a device flow or use a token again; its
-- installations stay as history.
UPDATE app_clients
SET status = 'suspended', updated_at = CURRENT_TIMESTAMP
WHERE client_id = sqlc.arg('client_id') AND status = 'active';

-- name: CreateDeviceAuthorization :one
INSERT INTO app_device_authorizations (
    app_client_id, device_code_hash, user_code_hash, requested_scopes, expires_at
) VALUES (
    sqlc.arg('app_client_id'), sqlc.arg('device_code_hash'), sqlc.arg('user_code_hash'),
    sqlc.arg('requested_scopes'), sqlc.arg('expires_at')
)
RETURNING *;

-- name: GetDeviceAuthorizationByDeviceCode :one
-- The token endpoint's lookup. It keeps the client's row so the caller can
-- refuse a device code presented for another client.
SELECT sqlc.embed(a), c.client_id, c.status AS client_status
FROM app_device_authorizations AS a
JOIN app_clients AS c ON c.id = a.app_client_id
WHERE a.device_code_hash = sqlc.arg('device_code_hash');

-- name: GetDeviceAuthorizationByUserCode :one
-- The verification page's lookup, with the app's name for the consent screen.
SELECT sqlc.embed(a), c.client_id, c.display_name
FROM app_device_authorizations AS a
JOIN app_clients AS c ON c.id = a.app_client_id
WHERE a.user_code_hash = sqlc.arg('user_code_hash');

-- name: ApproveDeviceAuthorization :one
UPDATE app_device_authorizations
SET status = 'approved',
    tenant_id = sqlc.arg('tenant_id'),
    granted_scopes = sqlc.arg('granted_scopes'),
    approved_by = sqlc.arg('approved_by'),
    approved_identity_id = sqlc.arg('approved_identity_id'),
    installation_id = sqlc.arg('installation_id'),
    approved_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND status = 'pending'
  AND expires_at > CURRENT_TIMESTAMP
RETURNING *;

-- name: DenyDeviceAuthorization :execrows
UPDATE app_device_authorizations
SET status = 'denied'
WHERE id = sqlc.arg('id')
  AND status = 'pending'
  AND expires_at > CURRENT_TIMESTAMP;

-- name: ConsumeDeviceAuthorization :execrows
-- A device code issues one token pair. The token endpoint marks it consumed, so
-- a repeated poll cannot mint another.
UPDATE app_device_authorizations
SET status = 'consumed'
WHERE id = sqlc.arg('id') AND status = 'approved';

-- name: DeleteExpiredDeviceAuthorizations :execrows
DELETE FROM app_device_authorizations
WHERE expires_at < CURRENT_TIMESTAMP - interval '1 day';

-- name: CreateInstallation :one
INSERT INTO app_installations (
    app_client_id, tenant_id, granted_scopes, approved_by, approved_identity_id
) VALUES (
    sqlc.arg('app_client_id'), sqlc.arg('tenant_id'), sqlc.arg('granted_scopes'),
    sqlc.arg('approved_by'), sqlc.arg('approved_identity_id')
)
RETURNING *;

-- name: GetInstallation :one
SELECT sqlc.embed(i), c.client_id, c.display_name
FROM app_installations AS i
JOIN app_clients AS c ON c.id = i.app_client_id
WHERE i.id = sqlc.arg('id') AND i.tenant_id = sqlc.arg('tenant_id');

-- name: GetInstallationByID :one
-- The token endpoint's lookup: it knows the installation only from the device
-- authorization or the token row, not from a request's workspace.
SELECT sqlc.embed(i), c.client_id, c.status AS client_status
FROM app_installations AS i
JOIN app_clients AS c ON c.id = i.app_client_id
WHERE i.id = sqlc.arg('id');

-- name: GetLiveInstallation :one
SELECT * FROM app_installations
WHERE app_client_id = sqlc.arg('app_client_id')
  AND tenant_id = sqlc.arg('tenant_id')
  AND status = 'active';

-- name: ListInstallationsByTenant :many
SELECT sqlc.embed(i), c.client_id, c.display_name
FROM app_installations AS i
JOIN app_clients AS c ON c.id = i.app_client_id
WHERE i.tenant_id = sqlc.arg('tenant_id')
ORDER BY i.approved_at DESC, i.id DESC;

-- name: RevokeInstallation :execrows
-- Ends the installation and every token it holds. The row stays as history, so
-- the workspace can tell who approved what.
UPDATE app_installations
SET status = 'revoked', revoked_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
  AND status = 'active';

-- name: RevokeInstallationTokens :exec
UPDATE app_tokens
SET revoked_at = CURRENT_TIMESTAMP, refresh_revoked_at = CURRENT_TIMESTAMP
WHERE installation_id = sqlc.arg('installation_id')
  AND revoked_at IS NULL;

-- name: TouchInstallation :exec
-- Records a use, at most once a minute per installation.
UPDATE app_installations
SET last_used_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND (last_used_at IS NULL OR last_used_at < CURRENT_TIMESTAMP - interval '1 minute');

-- name: CreateAppToken :one
INSERT INTO app_tokens (installation_id, refresh_token_hash, expires_at, refresh_expires_at)
VALUES (
    sqlc.arg('installation_id'), sqlc.arg('refresh_token_hash'),
    sqlc.arg('expires_at'), sqlc.arg('refresh_expires_at')
)
RETURNING *;

-- name: GetAppToken :one
-- Resolves an access token's ID to everything the request needs: the token's
-- state, its installation and the client, so revocation of any of them ends
-- access on the next request.
SELECT sqlc.embed(t), sqlc.embed(i), c.client_id, c.status AS client_status
FROM app_tokens AS t
JOIN app_installations AS i ON i.id = t.installation_id
JOIN app_clients AS c ON c.id = i.app_client_id
WHERE t.id = sqlc.arg('id');

-- name: GetAppTokenByRefreshHash :one
SELECT sqlc.embed(t), sqlc.embed(i), c.client_id, c.status AS client_status
FROM app_tokens AS t
JOIN app_installations AS i ON i.id = t.installation_id
JOIN app_clients AS c ON c.id = i.app_client_id
WHERE t.refresh_token_hash = sqlc.arg('refresh_token_hash');

-- name: RotateAppToken :execrows
-- A refresh token is spent by rotating it: the old row keeps its access token
-- until it expires but can never be refreshed again.
UPDATE app_tokens
SET refresh_revoked_at = CURRENT_TIMESTAMP, replaced_by = sqlc.arg('replaced_by')
WHERE id = sqlc.arg('id') AND refresh_revoked_at IS NULL;

-- name: RevokeAppToken :execrows
UPDATE app_tokens
SET revoked_at = CURRENT_TIMESTAMP, refresh_revoked_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id') AND revoked_at IS NULL;

-- name: TouchAppToken :exec
UPDATE app_tokens
SET last_used_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND (last_used_at IS NULL OR last_used_at < CURRENT_TIMESTAMP - interval '1 minute');
