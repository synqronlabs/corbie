-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- Retention deletes for identity rows. Each cutoff is the end of the row's
-- retention window, so a row is removed once it has been terminal since before
-- the cutoff. System mail jobs are not deleted: their unique (kind, dedupe_key)
-- is what suppresses a repeat notice, and the only row for a key is the newest.

-- name: DeleteExpiredAuthSessions :execrows
DELETE FROM auth_sessions
WHERE expires_at < sqlc.arg('cutoff')
   OR (revoked_at IS NOT NULL AND revoked_at < sqlc.arg('cutoff'));

-- name: DeleteFinishedWorkspaceInvites :execrows
DELETE FROM workspace_invites
WHERE (status = 'pending' AND expires_at < sqlc.arg('cutoff'))
   OR (status = 'accepted' AND accepted_at < sqlc.arg('cutoff'))
   OR (status = 'revoked' AND updated_at < sqlc.arg('cutoff'));

-- name: DeleteFinishedAPITokens :execrows
DELETE FROM api_tokens
WHERE (expires_at IS NOT NULL AND expires_at < sqlc.arg('cutoff'))
   OR (revoked_at IS NOT NULL AND revoked_at < sqlc.arg('cutoff'));

-- name: DeleteFinishedAppTokens :execrows
DELETE FROM app_tokens
WHERE refresh_expires_at < sqlc.arg('cutoff');
