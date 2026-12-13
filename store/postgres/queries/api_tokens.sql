-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: CreateAPIToken :one
INSERT INTO api_tokens (tenant_id, name, token_hash, scopes, created_by, expires_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetAPITokenByHash :one
SELECT * FROM api_tokens
WHERE token_hash = $1;

-- name: TouchAPIToken :exec
-- Records a use, at most once a minute per token.
UPDATE api_tokens
SET last_used_at = CURRENT_TIMESTAMP
WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < CURRENT_TIMESTAMP - interval '1 minute');

-- name: ListAPITokensPage :many
-- One page of a workspace's tokens that are not revoked, newest first.
SELECT * FROM api_tokens
WHERE tenant_id = sqlc.arg('tenant_id')
  AND revoked_at IS NULL
  AND (NOT sqlc.arg('has_cursor')::boolean
       OR (created_at, id) < (sqlc.arg('after_created_at')::timestamptz, sqlc.arg('after_id')::uuid))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('row_limit');

-- name: RevokeAPIToken :execrows
UPDATE api_tokens
SET revoked_at = CURRENT_TIMESTAMP
WHERE tenant_id = $1 AND id = $2 AND revoked_at IS NULL;

-- name: CreateInvite :one
INSERT INTO workspace_invites (tenant_id, role, email, invited_by, expires_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: ListInvitesPage :many
SELECT * FROM workspace_invites
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (NOT sqlc.arg('has_cursor')::boolean
       OR (created_at, id) < (sqlc.arg('after_created_at')::timestamptz, sqlc.arg('after_id')::uuid))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('row_limit');

-- name: LockInviteByID :one
-- The invite an accepted mail token named, locked; the token's mail job carries no tenant check, so
-- the caller compares the job's tenant with the invite's.
SELECT * FROM workspace_invites
WHERE id = $1
FOR UPDATE;

-- name: LockInvite :one
SELECT * FROM workspace_invites
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: MarkInviteAwaitingConfirmation :exec
-- Records who accepted an invite whose acceptance a member must confirm; it stays pending.
UPDATE workspace_invites
SET accepted_by = $2, accepted_identity_id = $3, updated_at = CURRENT_TIMESTAMP
WHERE id = $1 AND status = 'pending';

-- name: MarkInviteAccepted :exec
UPDATE workspace_invites
SET status = 'accepted', accepted_by = $2, accepted_identity_id = $3, accepted_at = CURRENT_TIMESTAMP,
    updated_at = CURRENT_TIMESTAMP
WHERE id = $1 AND status = 'pending';

-- name: RevokeInvite :execrows
UPDATE workspace_invites
SET status = 'revoked', updated_at = CURRENT_TIMESTAMP
WHERE tenant_id = $1 AND id = $2 AND status = 'pending';
