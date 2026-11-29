-- name: CreateIPAddress :one
WITH eligible_pool AS MATERIALIZED (
    SELECT pools.id
    FROM ip_pools AS pools
    JOIN ip_pool_lifecycle AS lifecycle ON lifecycle.pool_id = pools.id
    WHERE pools.id = sqlc.arg('pool_id')
      AND lifecycle.status IN ('provisioning', 'active')
    FOR UPDATE OF pools, lifecycle
)
INSERT INTO ip_addresses (
    ip_address,
    pool_id,
    warmup_started_at,
    warmup_start_rate_per_day,
    warmup_max_rate_per_day,
    warmup_duration_seconds,
    max_concurrency
)
SELECT
    sqlc.arg('ip_address'),
    eligible_pool.id,
    COALESCE(sqlc.narg('warmup_started_at')::timestamptz, CURRENT_TIMESTAMP),
    COALESCE(sqlc.narg('warmup_start_rate_per_day')::double precision, 100)::numeric(12, 3),
    COALESCE(sqlc.narg('warmup_max_rate_per_day')::double precision, 10000)::numeric(12, 3),
    COALESCE(sqlc.narg('warmup_duration_seconds')::bigint, 2592000),
    COALESCE(sqlc.narg('max_concurrency')::integer, 1)
FROM eligible_pool
RETURNING *;

-- name: LockDedicatedPoolTenantsForIPAddressCreate :many
SELECT tenant.id
FROM dedicated_ip_leases lease
JOIN tenants tenant ON tenant.id = lease.tenant_id
WHERE lease.pool_id = $1
ORDER BY tenant.id
FOR UPDATE OF tenant;

-- name: LockIPPoolForIPAddressCreate :one
SELECT pools.id
FROM ip_pools pools
JOIN ip_pool_lifecycle lifecycle ON lifecycle.pool_id = pools.id
WHERE pools.id = $1
FOR UPDATE OF pools, lifecycle;

-- name: GetIPAddress :one
SELECT * FROM ip_addresses
WHERE id = $1;

-- name: GetIPAddressByPool :one
SELECT * FROM ip_addresses WHERE id = sqlc.arg('id') AND pool_id = sqlc.arg('pool_id');

-- name: ListIPAddressesByPool :many
SELECT * FROM ip_addresses
WHERE pool_id = $1
ORDER BY id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListIPAddressesByPoolV2 :many
SELECT * FROM ip_addresses
WHERE pool_id = sqlc.arg('pool_id')
  AND (NOT sqlc.arg('has_cursor')::boolean OR id > sqlc.arg('after_id')::uuid)
ORDER BY id
LIMIT sqlc.arg('limit');

-- name: CountIPAddressesByPool :one
SELECT COUNT(*)::bigint
FROM ip_addresses
WHERE pool_id = $1;

-- name: UpdateIPAddressStatus :one
UPDATE ip_addresses AS address
SET status = sqlc.arg('status')
FROM ip_pool_lifecycle AS lifecycle
WHERE address.id = sqlc.arg('id')
  AND lifecycle.pool_id = address.pool_id
  AND (sqlc.arg('status')::varchar <> 'active' OR lifecycle.status IN ('provisioning', 'active'))
RETURNING address.*;

-- name: UpdateIPAddressReputationScore :one
UPDATE ip_addresses
SET reputation_score = $2
WHERE id = $1
RETURNING *;

-- name: DeleteIPAddress :one
DELETE FROM ip_addresses
WHERE id = $1
  AND status = 'paused'
RETURNING id;
