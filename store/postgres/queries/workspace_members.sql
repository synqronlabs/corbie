-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: ListActiveWorkspaceOwnerEmails :many
-- The addresses a workspace's notices go to: every active owner that has one.
-- Owners are equal (docs/concepts/identity/README.md), so each gets the notice.
SELECT users.id AS user_id, users.email::text AS email
FROM workspace_members AS members
JOIN users ON users.id = members.user_id
WHERE members.tenant_id = sqlc.arg('tenant_id')
  AND members.role = 'owner'
  AND users.status = 'active'
  AND NULLIF(btrim(users.email), '') IS NOT NULL
ORDER BY members.created_at, users.id;

-- name: ListMembershipsByUser :many
-- The workspaces a user belongs to, closed ones included, in slug order.
SELECT m.tenant_id, t.slug, m.role
FROM workspace_members m
JOIN tenants t ON t.id = m.tenant_id
WHERE m.user_id = $1
ORDER BY t.slug;

-- name: GetMemberRole :one
SELECT role FROM workspace_members
WHERE tenant_id = $1 AND user_id = $2;

-- name: CreateMember :one
INSERT INTO workspace_members (tenant_id, user_id, role, invited_by)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: ListMembersPage :many
-- One page of a workspace's members by when they joined, after (after_created_at, after_user_id)
-- when has_cursor is set.
SELECT m.user_id, m.role, m.created_at, u.display_name, u.email
FROM workspace_members m
JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = sqlc.arg('tenant_id')
  AND (NOT sqlc.arg('has_cursor')::boolean
       OR (m.created_at, m.user_id) > (sqlc.arg('after_created_at')::timestamptz, sqlc.arg('after_user_id')::uuid))
ORDER BY m.created_at, m.user_id
LIMIT sqlc.arg('row_limit');

-- name: GetMember :one
SELECT m.user_id, m.role, m.created_at, u.display_name, u.email
FROM workspace_members m
JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = $1 AND m.user_id = $2;

-- name: LockTenantMembers :one
-- Locks the workspace row so membership changes are serialized and the owner count holds.
SELECT id FROM tenants
WHERE id = $1
FOR UPDATE;

-- name: CountOwners :one
SELECT count(*) FROM workspace_members
WHERE tenant_id = $1 AND role = 'owner';

-- name: UpdateMemberRole :one
UPDATE workspace_members
SET role = $3, updated_at = CURRENT_TIMESTAMP
WHERE tenant_id = $1 AND user_id = $2
RETURNING *;

-- name: DeleteMember :execrows
DELETE FROM workspace_members
WHERE tenant_id = $1 AND user_id = $2;
