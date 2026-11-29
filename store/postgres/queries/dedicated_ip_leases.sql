-- name: CreateDedicatedIPLease :one
WITH eligible_pool AS MATERIALIZED (
    SELECT pools.id
    FROM ip_pools AS pools
    JOIN ip_pool_lifecycle AS lifecycle ON lifecycle.pool_id = pools.id
    WHERE pools.id = sqlc.arg('pool_id')
      AND pools.pool_type = 'dedicated'
      AND lifecycle.status = 'provisioning'
    FOR UPDATE OF pools, lifecycle
)
INSERT INTO dedicated_ip_leases (tenant_id, pool_id, ref)
SELECT sqlc.arg('tenant_id'), eligible_pool.id, sqlc.arg('ref')
FROM eligible_pool
RETURNING *;

-- name: DeriveDedicatedIPLeaseRef :one
-- The default lease ref is the pool name made reference-safe, suffixed with
-- the pool ID prefix when the tenant already uses that ref.
SELECT CASE
    WHEN EXISTS (
        SELECT 1 FROM dedicated_ip_leases AS lease
        WHERE lease.tenant_id = sqlc.arg('tenant_id') AND lease.ref = base.ref
    ) THEN left(base.ref, 90) || '-' || left(pool.id::text, 8)
    ELSE base.ref
END::text AS ref
FROM ip_pools AS pool
CROSS JOIN LATERAL (
    SELECT COALESCE(
        NULLIF(trim(BOTH '-._' FROM left(lower(regexp_replace(pool.name, '[^A-Za-z0-9._-]+', '-', 'g')), 100)), ''),
        'pool-' || left(pool.id::text, 8)
    ) AS ref
) AS base
WHERE pool.id = sqlc.arg('pool_id');

-- name: GetDedicatedIPLeaseByRef :one
-- Resolves a script's deps.pool name to the tenant's leased, active,
-- dedicated pool.
SELECT lease.tenant_id, lease.pool_id, lease.ref, pools.stream_type
FROM dedicated_ip_leases AS lease
JOIN ip_pools AS pools ON pools.id = lease.pool_id
JOIN ip_pool_lifecycle AS lifecycle ON lifecycle.pool_id = pools.id
WHERE lease.tenant_id = sqlc.arg('tenant_id')
  AND lease.ref = sqlc.arg('ref')
  AND pools.pool_type = 'dedicated'
  AND lifecycle.status = 'active';

-- name: LockTenantForDedicatedIPLeaseCreate :one
SELECT id
FROM tenants
WHERE id = $1
FOR UPDATE;

-- name: GetDedicatedIPLease :one
SELECT * FROM dedicated_ip_leases
WHERE tenant_id = $1 AND pool_id = $2;

-- name: ListDedicatedIPLeasesByTenant :many
SELECT * FROM dedicated_ip_leases
WHERE tenant_id = $1
ORDER BY assigned_at;

-- name: ListDedicatedIPPoolsByTenant :many
SELECT
    pools.id,
    pools.name,
    pools.stream_type,
    leases.ref
FROM dedicated_ip_leases AS leases
JOIN ip_pools AS pools ON pools.id = leases.pool_id
JOIN ip_pool_lifecycle AS lifecycle ON lifecycle.pool_id = pools.id
WHERE leases.tenant_id = sqlc.arg('tenant_id')
  AND lower(trim(pools.pool_type)) = 'dedicated'
  AND lifecycle.status = 'active'
ORDER BY pools.name, pools.id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListDedicatedIPPoolsByTenantV2 :many
SELECT pools.id, pools.name, pools.stream_type, leases.ref
FROM dedicated_ip_leases AS leases
JOIN ip_pools AS pools ON pools.id = leases.pool_id
JOIN ip_pool_lifecycle AS lifecycle ON lifecycle.pool_id = pools.id
WHERE leases.tenant_id = sqlc.arg('tenant_id')
  AND lower(trim(pools.pool_type)) = 'dedicated'
  AND lifecycle.status = 'active'
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(pools.name) > lower(sqlc.arg('after_name')::text)
      OR (lower(pools.name) = lower(sqlc.arg('after_name')::text) AND pools.id > sqlc.arg('after_id')::uuid)
  )
ORDER BY lower(pools.name), pools.id
LIMIT sqlc.arg('limit');

-- name: ListDedicatedIPLeasesByPool :many
SELECT * FROM dedicated_ip_leases
WHERE pool_id = $1
ORDER BY assigned_at;

-- name: ListDedicatedIPLeases :many
SELECT * FROM dedicated_ip_leases
ORDER BY assigned_at, tenant_id, pool_id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListDedicatedIPLeasesV2 :many
SELECT leases.tenant_id, tenants.slug AS tenant_slug, leases.pool_id, leases.ref, leases.assigned_at
FROM dedicated_ip_leases AS leases
JOIN tenants ON tenants.id = leases.tenant_id
WHERE NOT sqlc.arg('has_cursor')::boolean
   OR tenants.slug > sqlc.arg('after_tenant_slug')::text
   OR (tenants.slug = sqlc.arg('after_tenant_slug')::text AND leases.pool_id > sqlc.arg('after_pool_id')::uuid)
ORDER BY tenants.slug, leases.pool_id
LIMIT sqlc.arg('limit');

-- name: DeleteDedicatedIPLease :one
DELETE FROM dedicated_ip_leases AS leases
USING ip_pool_lifecycle AS lifecycle
WHERE leases.tenant_id = sqlc.arg('tenant_id')
  AND leases.pool_id = sqlc.arg('pool_id')
  AND lifecycle.pool_id = leases.pool_id
  AND lifecycle.status = 'retired'
RETURNING leases.*;

-- name: GetIPPoolDeliveryAuthorization :one
SELECT
    pools.pool_type,
    lifecycle.status,
    EXISTS (
        SELECT 1
        FROM dedicated_ip_leases AS leases
        WHERE leases.pool_id = pools.id
          AND leases.tenant_id = sqlc.arg('tenant_id')
    ) AS tenant_owns_pool
FROM ip_pools AS pools
JOIN ip_pool_lifecycle AS lifecycle ON lifecycle.pool_id = pools.id
WHERE pools.id = sqlc.arg('pool_id');
