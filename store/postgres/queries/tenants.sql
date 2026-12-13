-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- The read the mail path needs ahead of controlplane/tenant, which owns the rest of this file
-- (docs/porting/inventory.md).

-- name: GetTenant :one
SELECT * FROM tenants
WHERE id = $1;

-- name: GetTenantBySlug :one
SELECT * FROM tenants
WHERE slug = $1;

-- name: ListTenantsPage :many
-- One page of workspaces in slug order, after (after_slug, after_id) when has_cursor is set, with
-- the scopes each is held in.
SELECT sqlc.embed(t),
       EXISTS (SELECT 1 FROM tenant_holds h WHERE h.tenant_id = t.id AND h.scope = 'access') AS access_held,
       EXISTS (SELECT 1 FROM tenant_holds h WHERE h.tenant_id = t.id AND h.scope = 'outbound') AS outbound_held
FROM tenants t
WHERE NOT sqlc.arg('has_cursor')::boolean
   OR (t.slug, t.id) > (sqlc.arg('after_slug')::text, sqlc.arg('after_id')::uuid)
ORDER BY t.slug, t.id
LIMIT sqlc.arg('row_limit');

-- name: CreateTenant :one
INSERT INTO tenants (slug)
VALUES ($1)
RETURNING *;

-- name: CloseTenant :one
-- Closes an active workspace. A closed workspace is not changed, so no row is returned for one.
UPDATE tenants
SET status = 'closing', closing_at = CURRENT_TIMESTAMP
WHERE slug = $1 AND status = 'active'
RETURNING *;
