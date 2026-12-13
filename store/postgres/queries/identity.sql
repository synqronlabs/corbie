-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: GetUserIdentityBySubject :one
SELECT sqlc.embed(i), u.status AS user_status
FROM user_identities i
JOIN users u ON u.id = i.user_id
WHERE i.issuer = $1 AND i.subject = $2;

-- name: CreateUser :one
INSERT INTO users (display_name, email)
VALUES ($1, $2)
RETURNING *;

-- name: CreateUserIdentity :one
INSERT INTO user_identities (user_id, issuer, subject, provider_kind, email, email_verified)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: TouchUserIdentity :one
-- Records a sign-in through the identity, with the email the provider reports now.
UPDATE user_identities
SET email = $2, email_verified = $3, last_seen_at = CURRENT_TIMESTAMP
WHERE id = $1
RETURNING *;

-- name: GetUser :one
SELECT * FROM users
WHERE id = $1;

-- name: LockUser :one
-- Locks the user row so changes to their sign-in methods are serialized.
SELECT * FROM users
WHERE id = $1
FOR UPDATE;

-- name: ListUserIdentities :many
-- A user's sign-in methods, oldest first. The API shows the provider kind, the last-seen email, and
-- timestamps, never the issuer or subject.
SELECT * FROM user_identities
WHERE user_id = $1
ORDER BY created_at, id;

-- name: GetUserIdentityForUser :one
-- One sign-in method of one user, so a caller cannot name another account's identity.
SELECT * FROM user_identities
WHERE id = $1 AND user_id = $2;

-- name: CountOtherIdentityProviders :one
-- An account must always keep at least one identity provider, and a passkey is not one. Counts the
-- user's provider identities other than the method being removed, so removing a passkey leaves the
-- count unchanged and removing the last provider yields zero.
SELECT count(*) FROM user_identities
WHERE user_id = $1 AND id <> $2 AND provider_kind <> 'webauthn';

-- name: DeleteUserIdentity :execrows
DELETE FROM user_identities
WHERE id = $1 AND user_id = $2;

-- name: CountUserMemberships :one
SELECT count(*) FROM workspace_members
WHERE user_id = $1;

-- name: CountInstallationsApprovedBy :one
-- Every installation row the user approved, revoked ones included: the row is kept as history and
-- deleting the user would cascade it away.
SELECT count(*) FROM app_installations
WHERE approved_by = $1;

-- name: DeleteUser :execrows
DELETE FROM users
WHERE id = $1;

-- name: CreateWebAuthnCredential :one
INSERT INTO webauthn_credentials (identity_id, rp_id, credential, aaguid, sign_count)
VALUES (sqlc.arg('identity_id'), sqlc.arg('rp_id'), sqlc.arg('credential'), sqlc.arg('aaguid'), sqlc.arg('sign_count'))
RETURNING *;

-- name: GetWebAuthnCredential :one
SELECT * FROM webauthn_credentials
WHERE identity_id = $1;

-- name: ListWebAuthnCredentialsByUser :many
-- The credential records of every passkey the user has, for the WebAuthn user object and the
-- registration exclude list.
SELECT c.*
FROM webauthn_credentials AS c
JOIN user_identities AS i ON i.id = c.identity_id
WHERE i.user_id = $1
ORDER BY c.created_at, c.identity_id;

-- name: UpdateWebAuthnCredentialUsage :one
-- The library requires the credential record, including the sign count and flags, to be written
-- back after every successful sign-in.
UPDATE webauthn_credentials
SET credential = sqlc.arg('credential'),
    sign_count = sqlc.arg('sign_count'),
    last_used_at = CURRENT_TIMESTAMP
WHERE identity_id = sqlc.arg('identity_id')
RETURNING *;

-- name: CreateAuthSession :one
INSERT INTO auth_sessions (token_hash, user_id, identity_id, expires_at)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetAuthSessionByTokenHash :one
-- The session a bearer token names, with its user's state. Expiry and revocation are the caller's
-- to check, so it can tell them apart in its logs.
SELECT sqlc.embed(s), u.status AS user_status, u.is_platform_admin, i.provider_kind AS identity_kind
FROM auth_sessions s
JOIN users u ON u.id = s.user_id
JOIN user_identities i ON i.id = s.identity_id
WHERE s.token_hash = $1;

-- name: TouchAuthSession :exec
-- Moves the idle timeout forward, at most once a minute per session.
UPDATE auth_sessions
SET last_seen_at = CURRENT_TIMESTAMP
WHERE id = $1 AND last_seen_at < CURRENT_TIMESTAMP - interval '1 minute';

-- name: RevokeAuthSession :exec
UPDATE auth_sessions
SET revoked_at = CURRENT_TIMESTAMP
WHERE id = $1 AND revoked_at IS NULL;

-- name: GetUserIdentity :one
SELECT * FROM user_identities
WHERE id = $1;

-- name: SetUserPlatformAdmin :one
-- The only write to the flag. An operator command calls it and records the
-- change in the audit log; no API operation can reach it.
UPDATE users
SET is_platform_admin = sqlc.arg('is_platform_admin'),
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: GetVerifiedUserIdentityByEmail :one
-- The identity of a user whose provider reports email as verified, matched case-insensitively.
-- Acceptance uses it to join the invitee when the signed-in identity is not the one that was
-- invited, and the audit row names the identity that actually matched.
SELECT * FROM user_identities
WHERE user_id = sqlc.arg('user_id')
  AND email_verified
  AND lower(email) = lower(sqlc.arg('email'))
ORDER BY last_seen_at DESC, id DESC
LIMIT 1;

-- name: ListPendingInvitesForUser :many
-- The invites a signed-in user can act on, matched the way acceptance matches: every address the
-- user's identities report as verified. Only pending, unexpired rows count.
SELECT DISTINCT i.id, i.tenant_id, i.role, i.created_at, i.expires_at, t.slug
FROM workspace_invites AS i
JOIN tenants AS t ON t.id = i.tenant_id
JOIN user_identities AS ui ON lower(ui.email) = lower(i.email) AND ui.email_verified
WHERE ui.user_id = sqlc.arg('user_id')
  AND i.status = 'pending'
  AND i.expires_at > CURRENT_TIMESTAMP
ORDER BY i.created_at DESC, i.id DESC;

-- Sign-up (control_plane.identity.sign_up). A first sign-in that would create a user takes this
-- transaction-scoped lock before deciding, so two people cannot both become an empty
-- installation's first user.
-- name: LockSignUp :exec
SELECT pg_advisory_xact_lock(hashtextextended('corbie.sign_up', 0));

-- name: AnyUserExists :one
SELECT EXISTS (SELECT 1 FROM users);

-- A pending, unexpired invite to the address, matched as invite acceptance matches it.
-- name: PendingInviteExists :one
SELECT EXISTS (
  SELECT 1 FROM workspace_invites
  WHERE lower(email) = lower(sqlc.arg('email'))
    AND status = 'pending'
    AND expires_at > CURRENT_TIMESTAMP
);
