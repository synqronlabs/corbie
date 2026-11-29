-- name: CreateIPPool :one
INSERT INTO ip_pools (name, pool_type, stream_type)
VALUES ($1, $2, $3)
RETURNING *;

-- name: ReconcileIPPool :one
WITH existing AS MATERIALIZED (
    SELECT
        pools.id,
        pools.pool_type,
        pools.stream_type,
        lifecycle.status
    FROM ip_pools AS pools
    JOIN ip_pool_lifecycle AS lifecycle ON lifecycle.pool_id = pools.id
    WHERE pools.id = sqlc.arg('id')
    FOR UPDATE OF pools, lifecycle
), reconciled_pool AS (
    INSERT INTO ip_pools (id, name, pool_type, stream_type)
    SELECT
        sqlc.arg('id'),
        sqlc.arg('name')::varchar,
        sqlc.arg('pool_type')::varchar,
        sqlc.arg('stream_type')::varchar
    WHERE (
        NOT EXISTS (SELECT 1 FROM existing)
        AND sqlc.arg('status')::varchar = 'provisioning'
    ) OR (
        EXISTS (
            SELECT 1
            FROM existing
            WHERE (
                existing.status = sqlc.arg('status')::varchar
                OR (existing.status = 'provisioning' AND sqlc.arg('status')::varchar IN ('active', 'retired'))
                OR (existing.status = 'active' AND sqlc.arg('status')::varchar = 'draining')
                OR (existing.status = 'draining' AND sqlc.arg('status')::varchar IN ('active', 'retired'))
            )
        )
        AND (
            sqlc.arg('status')::varchar <> 'active'
            OR EXISTS (
                SELECT 1
                FROM ip_addresses
                WHERE pool_id = sqlc.arg('id')
                  AND status = 'active'
            )
        )
        AND (
            EXISTS (
                SELECT 1
                FROM existing
                WHERE pool_type = sqlc.arg('pool_type')::varchar
                  AND stream_type = sqlc.arg('stream_type')::varchar
            )
            OR (
                NOT EXISTS (SELECT 1 FROM ip_addresses WHERE pool_id = sqlc.arg('id'))
                AND NOT EXISTS (SELECT 1 FROM dedicated_ip_leases WHERE pool_id = sqlc.arg('id'))
            )
        )
    )
    ON CONFLICT (id) DO UPDATE
    SET name = EXCLUDED.name,
        pool_type = EXCLUDED.pool_type,
        stream_type = EXCLUDED.stream_type
    WHERE EXISTS (SELECT 1 FROM existing)
    RETURNING ip_pools.id, ip_pools.name, ip_pools.pool_type, ip_pools.stream_type
), updated_lifecycle AS (
    UPDATE ip_pool_lifecycle AS lifecycle
    SET status = sqlc.arg('status')::varchar
    FROM reconciled_pool
    WHERE lifecycle.pool_id = reconciled_pool.id
      AND EXISTS (SELECT 1 FROM existing)
    RETURNING lifecycle.status
)
SELECT
    reconciled_pool.id,
    reconciled_pool.name,
    reconciled_pool.pool_type,
    reconciled_pool.stream_type,
    CASE
        WHEN EXISTS (SELECT 1 FROM existing) THEN (SELECT status FROM updated_lifecycle)
        ELSE 'provisioning'::varchar
    END AS status
FROM reconciled_pool;

-- name: GetIPPool :one
SELECT * FROM ip_pools
WHERE id = $1;

-- name: GetIPPoolWithLifecycle :one
SELECT
    pools.id,
    pools.name,
    pools.pool_type,
    pools.stream_type,
    lifecycle.status
FROM ip_pools AS pools
JOIN ip_pool_lifecycle AS lifecycle ON lifecycle.pool_id = pools.id
WHERE pools.id = $1;

-- name: GetIPPoolLifecycle :one
SELECT status
FROM ip_pool_lifecycle
WHERE pool_id = $1;

-- name: GetIPPoolByName :one
SELECT * FROM ip_pools
WHERE name = $1;

-- name: ListIPPoolsWithLifecycle :many
SELECT
    pools.id,
    pools.name,
    pools.pool_type,
    pools.stream_type,
    lifecycle.status
FROM ip_pools AS pools
JOIN ip_pool_lifecycle AS lifecycle ON lifecycle.pool_id = pools.id
ORDER BY pools.name, pools.id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListIPPoolsWithLifecycleV2 :many
SELECT pools.id, pools.name, pools.pool_type, pools.stream_type, lifecycle.status
FROM ip_pools AS pools
JOIN ip_pool_lifecycle AS lifecycle ON lifecycle.pool_id = pools.id
WHERE NOT sqlc.arg('has_cursor')::boolean
   OR lower(pools.name) > lower(sqlc.arg('after_name')::text)
   OR (lower(pools.name) = lower(sqlc.arg('after_name')::text) AND pools.id > sqlc.arg('after_id')::uuid)
ORDER BY lower(pools.name), pools.id
LIMIT sqlc.arg('limit');

-- name: ListIPPoolsByStreamType :many
SELECT pools.*
FROM ip_pools AS pools
JOIN ip_pool_lifecycle AS lifecycle ON lifecycle.pool_id = pools.id
WHERE pools.stream_type = $1
  AND pools.pool_type = 'shared'
  AND lifecycle.status = 'active'
  AND EXISTS (
      SELECT 1
      FROM ip_addresses
      WHERE ip_addresses.pool_id = pools.id
        AND ip_addresses.status = 'active'
  )
ORDER BY pools.id ASC;

-- name: DeleteIPPool :one
DELETE FROM ip_pools AS pools
USING ip_pool_lifecycle AS lifecycle
WHERE pools.id = $1
  AND lifecycle.pool_id = pools.id
  AND lifecycle.status = 'retired'
  AND NOT EXISTS (
      SELECT 1 FROM ip_addresses WHERE pool_id = pools.id
  )
  AND NOT EXISTS (
      SELECT 1 FROM dedicated_ip_leases WHERE pool_id = pools.id
  )
RETURNING pools.id;
