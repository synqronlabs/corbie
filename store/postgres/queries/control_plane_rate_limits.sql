-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: ListControlPlaneOperationRateLimits :many
SELECT *
FROM control_plane_operation_rate_limits
ORDER BY operation_id;

-- name: GetControlPlaneOperationRateLimit :one
SELECT *
FROM control_plane_operation_rate_limits
WHERE operation_id = $1;

-- name: UpsertControlPlaneOperationRateLimit :one
INSERT INTO control_plane_operation_rate_limits (
    operation_id,
    requests_per_minute,
    burst
)
VALUES ($1, $2, $3)
ON CONFLICT (operation_id)
DO UPDATE SET
    requests_per_minute = EXCLUDED.requests_per_minute,
    burst = EXCLUDED.burst,
    updated_at = CURRENT_TIMESTAMP
RETURNING *;

-- name: DeleteControlPlaneOperationRateLimit :exec
DELETE FROM control_plane_operation_rate_limits
WHERE operation_id = $1;

-- name: ListTenantControlPlaneOperationRateLimitOverrides :many
SELECT *
FROM tenant_control_plane_operation_rate_limit_overrides
WHERE tenant_id = $1
ORDER BY operation_id;

-- name: GetTenantControlPlaneOperationRateLimitOverride :one
SELECT *
FROM tenant_control_plane_operation_rate_limit_overrides
WHERE tenant_id = $1
  AND operation_id = $2;

-- name: UpsertTenantControlPlaneOperationRateLimitOverride :one
INSERT INTO tenant_control_plane_operation_rate_limit_overrides (
    tenant_id,
    operation_id,
    requests_per_minute,
    burst
)
SELECT $1, defaults.operation_id, $3, $4
FROM control_plane_operation_rate_limits defaults
WHERE defaults.operation_id = $2
ON CONFLICT (tenant_id, operation_id)
DO UPDATE SET
    requests_per_minute = EXCLUDED.requests_per_minute,
    burst = EXCLUDED.burst,
    updated_at = CURRENT_TIMESTAMP
RETURNING *;

-- name: DeleteTenantControlPlaneOperationRateLimitOverride :exec
DELETE FROM tenant_control_plane_operation_rate_limit_overrides
WHERE tenant_id = $1
  AND operation_id = $2;

-- name: GetEffectiveControlPlaneOperationRateLimit :one
SELECT
    defaults.operation_id,
    COALESCE(overrides.requests_per_minute, defaults.requests_per_minute)::DOUBLE PRECISION AS requests_per_minute,
    COALESCE(overrides.burst, defaults.burst)::INT AS burst,
    COALESCE(overrides.updated_at, defaults.updated_at)::TIMESTAMP WITH TIME ZONE AS policy_updated_at
FROM control_plane_operation_rate_limits defaults
LEFT JOIN tenant_control_plane_operation_rate_limit_overrides overrides
    ON overrides.operation_id = defaults.operation_id
   AND overrides.tenant_id = $1
WHERE defaults.operation_id = $2;
