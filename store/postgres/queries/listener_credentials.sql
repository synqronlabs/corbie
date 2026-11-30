-- name: CreateListenerCredential :one
INSERT INTO listener_credentials (tenant_id, listener_id, username, secret_hash)
VALUES ($1, $2, $3, $4)
ON CONFLICT (username) DO NOTHING
RETURNING *;

-- name: LockTenantForCredentialCreate :one
SELECT id
FROM tenants
WHERE id = $1
FOR UPDATE;

-- name: GetListenerCredential :one
SELECT * FROM listener_credentials
WHERE id = $1;

-- name: GetListenerCredentialByListener :one
SELECT * FROM listener_credentials
WHERE id = sqlc.arg('id')
  AND listener_id = sqlc.arg('listener_id')
  AND tenant_id = sqlc.arg('tenant_id');

-- name: ListListenerCredentialsByUsername :many
-- Hot path: used to narrow candidates before hash verification.
SELECT * FROM listener_credentials
WHERE username = $1;

-- name: ListListenerCredentialNotificationCandidatesByUsername :many
-- Candidate listener credentials for a client notification connection, with
-- the listener state the authorization decision needs. The caller verifies the
-- secret hashes so the decision itself stays in one place rather than being
-- split across SQL and Go.
SELECT
    k.secret_hash,
    k.tenant_id,
    k.listener_id,
    l.listener_type,
    l.notifications_enabled
FROM listener_credentials k
JOIN listeners l ON l.id = k.listener_id
WHERE k.username = $1;

-- name: ListListenerCredentialsByListener :many
SELECT * FROM listener_credentials
WHERE listener_id = $1
ORDER BY id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListListenerCredentialsByListenerV2 :many
SELECT * FROM listener_credentials
WHERE listener_id = sqlc.arg('listener_id')
  AND tenant_id = sqlc.arg('tenant_id')
  AND (NOT sqlc.arg('has_cursor')::boolean OR id > sqlc.arg('after_id')::uuid)
ORDER BY id
LIMIT sqlc.arg('limit');

-- name: DeleteListenerCredential :exec
DELETE FROM listener_credentials
WHERE id = $1;

-- name: DeleteListenerCredentialByListener :one
DELETE FROM listener_credentials
WHERE id = sqlc.arg('id')
  AND listener_id = sqlc.arg('listener_id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;
