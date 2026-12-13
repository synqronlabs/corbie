-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: GetTenantFeature :one
-- A feature without a row is off.
SELECT COALESCE((
    SELECT enabled
    FROM tenant_features
    WHERE tenant_id = sqlc.arg('tenant_id')
      AND feature = sqlc.arg('feature')
), FALSE)::boolean AS enabled;

-- name: ListTenantFeatures :many
SELECT *
FROM tenant_features
WHERE tenant_id = $1
ORDER BY feature;

-- name: SetTenantFeature :one
INSERT INTO tenant_features (tenant_id, feature, enabled, updated_by)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('feature'), sqlc.arg('enabled'), sqlc.arg('updated_by'))
ON CONFLICT (tenant_id, feature) DO UPDATE
SET enabled = EXCLUDED.enabled,
    updated_by = EXCLUDED.updated_by,
    updated_at = CURRENT_TIMESTAMP
RETURNING *;
