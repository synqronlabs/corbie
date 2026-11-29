-- The read the mail path needs ahead of controlplane/tenant, which owns the rest of this file
-- (docs/porting/inventory.md).

-- name: GetTenant :one
SELECT * FROM tenants
WHERE id = $1;
