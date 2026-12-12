-- IPs are reported by the edge agent that holds them; an operator assigns each one to a pool, a
-- warmup schedule, and a status (core/docs/design/delivery.md, "IP inventory").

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
-- Places an IP in a pool with a warmup schedule. The pool must not be draining; the IP keeps its
-- status, so an active IP moves only between pools that can take it.
WITH eligible_pool AS MATERIALIZED (
    SELECT pools.id
    FROM ip_pools AS pools
    WHERE pools.id = sqlc.arg('pool_id')
      AND pools.status IN ('provisioning', 'active', 'paused')
    FOR UPDATE
)
UPDATE ip_addresses AS address
SET pool_id = eligible_pool.id,
    warmup_schedule_id = sqlc.narg('warmup_schedule_id'),
    warmup_started_at = sqlc.narg('warmup_started_at'),
    warmup_idle_through = NULL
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
-- its agent, PTR hostname, and FCrDNS check. A paused IP carries the reason.
UPDATE ip_addresses AS address
SET status = sqlc.arg('status'),
    pause_reason = CASE WHEN sqlc.arg('status')::varchar = 'paused' THEN sqlc.narg('pause_reason')::text END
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
    warmup_schedule_id = NULL,
    warmup_started_at = NULL,
    warmup_idle_through = NULL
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

-- name: ListWarmingIPAddresses :many
-- The IPs on a warmup schedule, with the schedule's steps, for the idle step-back
-- (store/postgres/migrations/00010_warmup_idle_and_warmth.sql).
SELECT
    address.id,
    address.warmup_started_at,
    address.warmup_idle_through,
    address.last_sent_at,
    schedule.steps
FROM ip_addresses AS address
JOIN warmup_schedules AS schedule ON schedule.id = address.warmup_schedule_id
WHERE address.warmup_started_at IS NOT NULL
ORDER BY address.id;

-- name: StepBackIdleIPAddress :execrows
-- Records an idle step-back. It applies only while the IP's warmup start, idle mark, and last send
-- are the ones the scheduler read, so a send or a new placement in between wins.
UPDATE ip_addresses
SET warmup_started_at = sqlc.arg('new_started_at'),
    warmup_idle_through = sqlc.arg('idle_through')
WHERE id = sqlc.arg('id')
  AND warmup_started_at = sqlc.arg('started_at')
  AND warmup_idle_through IS NOT DISTINCT FROM sqlc.narg('previous_idle_through')
  AND last_sent_at IS NOT DISTINCT FROM sqlc.narg('last_sent_at');
