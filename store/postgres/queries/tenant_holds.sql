-- The read the mail path needs ahead of controlplane/tenant, which owns writing holds
-- (docs/porting/inventory.md, boundary log 12). A scope is held while any owner holds it.

-- name: GetTenantHolds :one
SELECT
    EXISTS (
        SELECT 1 FROM tenant_holds AS holds
        WHERE holds.tenant_id = sqlc.arg('tenant_id') AND holds.scope = 'access'
    ) AS access,
    EXISTS (
        SELECT 1 FROM tenant_holds AS holds
        WHERE holds.tenant_id = sqlc.arg('tenant_id') AND holds.scope = 'outbound'
    ) AS outbound;

-- name: TenantAccessHeldBySlug :one
-- Whether the workspace named by slug is under an access hold, for the control plane's hold
-- middleware, which runs before controlplane/tenant resolves the workspace. An unknown slug is not
-- held; the operation itself answers that the workspace does not exist.
SELECT EXISTS (
    SELECT 1 FROM tenant_holds AS holds
    JOIN tenants ON tenants.id = holds.tenant_id
    WHERE tenants.slug = sqlc.arg('slug') AND holds.scope = 'access'
) AS held;

-- name: ListTenantHolds :many
SELECT * FROM tenant_holds
WHERE tenant_id = $1
ORDER BY scope, owner;

-- name: UpsertTenantHold :one
-- Sets owner's hold in scope, or replaces its reason; another owner's hold is not touched.
INSERT INTO tenant_holds (tenant_id, scope, owner, reason, set_by)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (tenant_id, scope, owner)
DO UPDATE SET reason = EXCLUDED.reason, set_by = EXCLUDED.set_by, set_at = CURRENT_TIMESTAMP
RETURNING *;

-- name: DeleteTenantHold :many
-- Releases owner's hold in scope; returns it when there was one.
DELETE FROM tenant_holds
WHERE tenant_id = $1 AND scope = $2 AND owner = $3
RETURNING *;

-- name: ReleaseTenantHolds :many
-- Releases every hold on a workspace, as closing it does.
DELETE FROM tenant_holds
WHERE tenant_id = $1
RETURNING *;

-- name: InsertTenantHoldEvent :exec
INSERT INTO tenant_hold_events (tenant_id, scope, owner, action, reason, actor)
VALUES ($1, $2, $3, $4, $5, $6);
