-- name: CreateAuditLog :one
-- Copied from mxRaven's control_plane_identity.sql, the only file that held it.
INSERT INTO audit_log (
    tenant_id,
    actor_id,
    actor_kind,
    action,
    resource_type,
    resource_id,
    status,
    details
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;
