-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: GetGlobalMTARateLimitOverride :one
SELECT * FROM global_mta_rate_limit_overrides
WHERE singleton = TRUE;

-- name: UpsertGlobalMTARateLimitOverride :one
INSERT INTO global_mta_rate_limit_overrides (
    singleton,
    message_rate_per_minute,
    recipient_rate_per_minute,
    task_rate_per_minute,
    burst,
    max_concurrency
)
VALUES (TRUE, $1, $2, $3, $4, $5)
ON CONFLICT (singleton)
DO UPDATE SET
    message_rate_per_minute = EXCLUDED.message_rate_per_minute,
    recipient_rate_per_minute = EXCLUDED.recipient_rate_per_minute,
    task_rate_per_minute = EXCLUDED.task_rate_per_minute,
    burst = EXCLUDED.burst,
    max_concurrency = EXCLUDED.max_concurrency,
    updated_at = CURRENT_TIMESTAMP
RETURNING *;

-- name: DeleteGlobalMTARateLimitOverride :exec
DELETE FROM global_mta_rate_limit_overrides
WHERE singleton = TRUE;

-- name: GetTenantMTARateLimitOverride :one
SELECT * FROM tenant_mta_rate_limit_overrides
WHERE tenant_id = $1;

-- name: UpsertTenantMTARateLimitOverride :one
INSERT INTO tenant_mta_rate_limit_overrides (
    tenant_id,
    message_rate_per_minute,
    recipient_rate_per_minute,
    task_rate_per_minute,
    burst,
    max_concurrency
)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (tenant_id)
DO UPDATE SET
    message_rate_per_minute = EXCLUDED.message_rate_per_minute,
    recipient_rate_per_minute = EXCLUDED.recipient_rate_per_minute,
    task_rate_per_minute = EXCLUDED.task_rate_per_minute,
    burst = EXCLUDED.burst,
    max_concurrency = EXCLUDED.max_concurrency,
    updated_at = CURRENT_TIMESTAMP
RETURNING *;

-- name: DeleteTenantMTARateLimitOverride :exec
DELETE FROM tenant_mta_rate_limit_overrides
WHERE tenant_id = $1;

-- name: GetListenerMTARateLimitOverride :one
SELECT * FROM listener_mta_rate_limit_overrides
WHERE listener_id = $1;

-- name: UpsertListenerMTARateLimitOverride :one
INSERT INTO listener_mta_rate_limit_overrides (
    listener_id,
    tenant_id,
    message_rate_per_minute,
    recipient_rate_per_minute,
    task_rate_per_minute,
    burst,
    max_concurrency
)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (listener_id)
DO UPDATE SET
    tenant_id = EXCLUDED.tenant_id,
    message_rate_per_minute = EXCLUDED.message_rate_per_minute,
    recipient_rate_per_minute = EXCLUDED.recipient_rate_per_minute,
    task_rate_per_minute = EXCLUDED.task_rate_per_minute,
    burst = EXCLUDED.burst,
    max_concurrency = EXCLUDED.max_concurrency,
    updated_at = CURRENT_TIMESTAMP
RETURNING *;

-- name: DeleteListenerMTARateLimitOverride :exec
DELETE FROM listener_mta_rate_limit_overrides
WHERE listener_id = $1;

-- name: GetMTARateLimitOverridesForListener :one
SELECT
    l.id AS listener_id,
    l.tenant_id AS tenant_id,
    go.message_rate_per_minute AS global_message_rate_per_minute,
    go.recipient_rate_per_minute AS global_recipient_rate_per_minute,
    go.task_rate_per_minute AS global_task_rate_per_minute,
    go.burst AS global_burst,
    go.max_concurrency AS global_max_concurrency,
    COALESCE(tqo.mta_message_rate_per_minute, spq.mta_message_rate_per_minute) AS limit_message_rate_per_minute,
    COALESCE(tqo.mta_recipient_rate_per_minute, spq.mta_recipient_rate_per_minute) AS limit_recipient_rate_per_minute,
    COALESCE(tqo.mta_task_rate_per_minute, spq.mta_task_rate_per_minute) AS limit_task_rate_per_minute,
    COALESCE(tqo.mta_burst, spq.mta_burst) AS limit_burst,
    COALESCE(tqo.mta_max_concurrency, spq.mta_max_concurrency) AS limit_max_concurrency,
    tovr.message_rate_per_minute AS tenant_message_rate_per_minute,
    tovr.recipient_rate_per_minute AS tenant_recipient_rate_per_minute,
    tovr.task_rate_per_minute AS tenant_task_rate_per_minute,
    tovr.burst AS tenant_burst,
    tovr.max_concurrency AS tenant_max_concurrency,
    lovr.message_rate_per_minute AS listener_message_rate_per_minute,
    lovr.recipient_rate_per_minute AS listener_recipient_rate_per_minute,
    lovr.task_rate_per_minute AS listener_task_rate_per_minute,
    lovr.burst AS listener_burst,
    lovr.max_concurrency AS listener_max_concurrency
FROM listeners l
LEFT JOIN global_mta_rate_limit_overrides go ON go.singleton = TRUE
LEFT JOIN LATERAL (
    SELECT sp.id
    FROM tenant_limit_profiles tspa
    JOIN limit_profiles sp ON sp.id = tspa.profile_id
    WHERE tspa.tenant_id = l.tenant_id
    UNION ALL
    SELECT sp.id
    FROM limit_profiles sp
    WHERE sp.is_default = TRUE
      AND NOT EXISTS (
          SELECT 1
          FROM tenant_limit_profiles tspa
          WHERE tspa.tenant_id = l.tenant_id
      )
    LIMIT 1
) selected_plan ON TRUE
LEFT JOIN limit_profile_limits spq ON spq.profile_id = selected_plan.id
LEFT JOIN tenant_limit_overrides tqo ON tqo.tenant_id = l.tenant_id
LEFT JOIN tenant_mta_rate_limit_overrides tovr ON tovr.tenant_id = l.tenant_id
LEFT JOIN listener_mta_rate_limit_overrides lovr ON lovr.listener_id = l.id
WHERE l.id = $1;
