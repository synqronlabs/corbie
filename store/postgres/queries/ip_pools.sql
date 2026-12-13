-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: CreateIPPool :one
-- A pool starts provisioning: the scheduler activates it once its stream and consumer exist
-- (core/docs/design/delivery.md, "Pools and queues").
INSERT INTO ip_pools (name, stream_type, weight, warmup_steps)
VALUES (sqlc.arg('name'), sqlc.arg('stream_type'), sqlc.arg('weight'), sqlc.narg('warmup_steps'))
RETURNING *;

-- name: ReconcileIPPool :one
-- Creates or updates a pool to the declared state. Allowed status changes: provisioning to active,
-- active to paused and back, active or paused to draining, and draining back to active. A pool
-- becomes active only with an active IP, and changes stream type only while it has no IPs and no
-- lease. A refused change returns no row.
WITH existing AS MATERIALIZED (
    SELECT pools.id, pools.stream_type, pools.status
    FROM ip_pools AS pools
    WHERE pools.id = sqlc.arg('id')
    FOR UPDATE
)
INSERT INTO ip_pools (id, name, stream_type, status, weight, warmup_steps)
SELECT
    sqlc.arg('id'),
    sqlc.arg('name')::varchar,
    sqlc.arg('stream_type')::varchar,
    sqlc.arg('status')::varchar,
    sqlc.arg('weight')::integer,
    sqlc.narg('warmup_steps')::jsonb
WHERE (
    NOT EXISTS (SELECT 1 FROM existing)
    AND sqlc.arg('status')::varchar = 'provisioning'
) OR (
    EXISTS (
        SELECT 1
        FROM existing
        WHERE existing.status = sqlc.arg('status')::varchar
           OR (existing.status = 'provisioning' AND sqlc.arg('status')::varchar = 'active')
           OR (existing.status = 'active' AND sqlc.arg('status')::varchar IN ('paused', 'draining'))
           OR (existing.status = 'paused' AND sqlc.arg('status')::varchar IN ('active', 'draining'))
           OR (existing.status = 'draining' AND sqlc.arg('status')::varchar = 'active')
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
        EXISTS (SELECT 1 FROM existing WHERE stream_type = sqlc.arg('stream_type')::varchar)
        OR (
            NOT EXISTS (SELECT 1 FROM ip_addresses WHERE pool_id = sqlc.arg('id'))
            AND NOT EXISTS (SELECT 1 FROM dedicated_ip_leases WHERE pool_id = sqlc.arg('id'))
        )
    )
)
ON CONFLICT (id) DO UPDATE
SET name = EXCLUDED.name,
    stream_type = EXCLUDED.stream_type,
    status = EXCLUDED.status,
    weight = EXCLUDED.weight,
    warmup_steps = EXCLUDED.warmup_steps
WHERE EXISTS (SELECT 1 FROM existing)
RETURNING *;

-- name: GetIPPool :one
SELECT * FROM ip_pools
WHERE id = $1;

-- name: GetIPPoolByName :one
SELECT * FROM ip_pools
WHERE name = $1;

-- name: ListIPPools :many
SELECT * FROM ip_pools AS pools
WHERE NOT sqlc.arg('has_cursor')::boolean
   OR lower(pools.name) > lower(sqlc.arg('after_name')::text)
   OR (lower(pools.name) = lower(sqlc.arg('after_name')::text) AND pools.id > sqlc.arg('after_id')::uuid)
ORDER BY lower(pools.name), pools.id
LIMIT sqlc.arg('limit');

-- name: ListIPPoolsByStreamType :many
-- The shared pools eligible for a stream type: active, not leased to a workspace, and holding at
-- least one active IP. The caller spreads recipients across them by effective weight: the stored
-- weight times the pool's warmth, never below 5% of the weight.
SELECT
    sqlc.embed(pools),
    (pools.weight * GREATEST(COALESCE(warmth.warmth, 1.0), 0.05))::double precision AS effective_weight
FROM ip_pools AS pools
LEFT JOIN ip_pool_warmth AS warmth ON warmth.pool_id = pools.id
WHERE pools.stream_type = $1
  AND pools.status = 'active'
  AND NOT EXISTS (
      SELECT 1 FROM dedicated_ip_leases AS lease WHERE lease.pool_id = pools.id
  )
  AND EXISTS (
      SELECT 1
      FROM ip_addresses
      WHERE ip_addresses.pool_id = pools.id
        AND ip_addresses.status = 'active'
  )
ORDER BY pools.id ASC;

-- name: DeleteIPPool :one
-- Retiring a drained pool deletes it; the scheduler then removes its stream and consumer.
DELETE FROM ip_pools AS pools
WHERE pools.id = $1
  AND pools.status = 'draining'
  AND NOT EXISTS (
      SELECT 1 FROM ip_addresses WHERE pool_id = pools.id
  )
  AND NOT EXISTS (
      SELECT 1 FROM dedicated_ip_leases WHERE pool_id = pools.id
  )
RETURNING pools.id;
