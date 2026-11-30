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
