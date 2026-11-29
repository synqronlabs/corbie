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
