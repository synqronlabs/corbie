-- name: ListActiveWorkspaceOwnerEmails :many
-- The addresses a workspace's notices go to: every active owner that has one.
-- Owners are equal (docs/design/identity.md), so each gets the notice.
SELECT users.id AS user_id, users.email::text AS email
FROM workspace_members AS members
JOIN users ON users.id = members.user_id
WHERE members.tenant_id = sqlc.arg('tenant_id')
  AND members.role = 'owner'
  AND users.status = 'active'
  AND NULLIF(btrim(users.email), '') IS NOT NULL
ORDER BY members.created_at, users.id;
