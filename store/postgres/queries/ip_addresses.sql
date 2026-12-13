-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- IPs are reported by the edge agent that holds them; an operator assigns each one to a pool and a
-- status (core/docs/design/delivery.md, "IP inventory"). Warmup follows the pool's steps from the
-- IP's warmup start.

-- name: ReportIPAddress :one
-- Records what an agent reports about an IP. An IP reported for the first time is provisioning with
-- no pool; a report never changes the operator's facts. A report without a day (an address the
-- agent declares before its pools are configured) keeps the day's count the warmup cap reads.
INSERT INTO ip_addresses (
    ip_address,
    bind_address,
    agent_id,
    ptr_hostname,
    fcrdns_checked_at,
    last_sent_at,
    sent_today,
    sent_today_date
)
VALUES (
    sqlc.arg('ip_address'),
    sqlc.narg('bind_address'),
    sqlc.arg('agent_id'),
    sqlc.narg('ptr_hostname'),
    sqlc.narg('fcrdns_checked_at'),
    sqlc.narg('last_sent_at'),
    sqlc.arg('sent_today'),
    sqlc.narg('sent_today_date')
)
ON CONFLICT (ip_address) DO UPDATE
SET bind_address = EXCLUDED.bind_address,
    agent_id = EXCLUDED.agent_id,
    ptr_hostname = EXCLUDED.ptr_hostname,
    fcrdns_checked_at = EXCLUDED.fcrdns_checked_at,
    last_sent_at = COALESCE(EXCLUDED.last_sent_at, ip_addresses.last_sent_at),
    sent_today = CASE WHEN EXCLUDED.sent_today_date IS NULL THEN ip_addresses.sent_today ELSE EXCLUDED.sent_today END,
    sent_today_date = COALESCE(EXCLUDED.sent_today_date, ip_addresses.sent_today_date)
RETURNING *;

-- name: AssignIPAddress :one
-- Places an IP in a pool. The pool must not be draining; the IP keeps its status, so an active IP
-- moves only between pools that can take it. warmup_started_at is null, so the IP's warmup starts
-- when it becomes active, unless the operator dates an already warm IP's start earlier.
WITH eligible_pool AS MATERIALIZED (
    SELECT pools.id
    FROM ip_pools AS pools
    WHERE pools.id = sqlc.arg('pool_id')
      AND pools.status IN ('provisioning', 'active', 'paused')
    FOR UPDATE
)
UPDATE ip_addresses AS address
SET pool_id = eligible_pool.id,
    warmup_started_at = sqlc.narg('warmup_started_at')
FROM eligible_pool
WHERE address.id = sqlc.arg('id')
RETURNING address.*;

-- name: LockDedicatedPoolTenantsForIPAddressAssign :many
SELECT tenant.id
FROM dedicated_ip_leases lease
JOIN tenants tenant ON tenant.id = lease.tenant_id
WHERE lease.pool_id = $1
ORDER BY tenant.id
FOR UPDATE OF tenant;

-- name: LockIPPoolForIPAddressAssign :one
SELECT pools.id
FROM ip_pools pools
WHERE pools.id = $1
FOR UPDATE;

-- name: GetIPAddress :one
SELECT * FROM ip_addresses
WHERE id = $1;

-- name: GetIPAddressByAddress :one
SELECT * FROM ip_addresses
WHERE ip_address = $1;

-- name: GetIPAddressByPool :one
SELECT * FROM ip_addresses WHERE id = sqlc.arg('id') AND pool_id = sqlc.arg('pool_id');

-- name: ListIPAddressesByPool :many
SELECT * FROM ip_addresses
WHERE pool_id = sqlc.arg('pool_id')
  AND (NOT sqlc.arg('has_cursor')::boolean OR id > sqlc.arg('after_id')::uuid)
ORDER BY id
LIMIT sqlc.arg('limit');

-- name: ListUnassignedIPAddresses :many
SELECT * FROM ip_addresses
WHERE pool_id IS NULL
ORDER BY id;

-- name: ListIPAddressesByAgent :many
SELECT * FROM ip_addresses
WHERE agent_id = $1
ORDER BY id;

-- name: CountIPAddressesByPool :one
SELECT COUNT(*)::bigint
FROM ip_addresses
WHERE pool_id = $1;

-- name: UpdateIPAddressStatus :one
-- An IP becomes active only in a pool that is provisioning or active; the table's checks require
-- its agent, PTR hostname, and FCrDNS check. A paused IP carries the reason. An IP's warmup starts
-- the first time it becomes active in its pool.
UPDATE ip_addresses AS address
SET status = sqlc.arg('status'),
    pause_reason = CASE WHEN sqlc.arg('status')::varchar = 'paused' THEN sqlc.narg('pause_reason')::text END,
    warmup_started_at = CASE
        WHEN sqlc.arg('status')::varchar = 'active' THEN COALESCE(address.warmup_started_at, CURRENT_TIMESTAMP)
        ELSE address.warmup_started_at
    END
FROM ip_pools AS pools
WHERE address.id = sqlc.arg('id')
  AND pools.id = address.pool_id
  AND (sqlc.arg('status')::varchar <> 'active' OR pools.status IN ('provisioning', 'active'))
RETURNING address.*;

-- name: ClearIPAddressPool :one
-- The drain sequence's last step: a paused IP leaves its pool before its agent is revoked. It
-- keeps its status and its agent, so a later assignment can place it again.
UPDATE ip_addresses
SET pool_id = NULL,
    warmup_started_at = NULL
WHERE id = sqlc.arg('id')
  AND pool_id = sqlc.arg('pool_id')
  AND status = 'paused'
RETURNING *;

-- name: DeleteIPAddress :one
-- Only an IP that is not sending can be removed.
DELETE FROM ip_addresses
WHERE id = $1
  AND status IN ('provisioning', 'paused')
RETURNING id;

-- name: RestartIdleIPAddressWarmup :execrows
-- An IP in a pool with warmup steps that has neither started its warmup nor sent since idle_before
-- starts its pool's ramp again from day 1 (core/docs/design/delivery.md, "Warmup and throttling").
UPDATE ip_addresses AS address
SET warmup_started_at = CURRENT_TIMESTAMP
FROM ip_pools AS pool
WHERE pool.id = address.pool_id
  AND pool.warmup_steps IS NOT NULL
  AND address.warmup_started_at < sqlc.arg('idle_before')
  AND (address.last_sent_at IS NULL OR address.last_sent_at < sqlc.arg('idle_before'));
