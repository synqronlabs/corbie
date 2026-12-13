-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: CreateSMTPForwardDestination :one
INSERT INTO smtp_forward_destinations (
    tenant_id,
    destination_ref,
    display_name,
    email_address
)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: LockTenantForSMTPForwardDestinationCreate :one
SELECT id
FROM tenants
WHERE id = $1
FOR UPDATE;

-- name: GetSMTPForwardDestinationByTenant :one
SELECT *
FROM smtp_forward_destinations
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id');

-- name: GetSMTPForwardDestination :one
SELECT *
FROM smtp_forward_destinations
WHERE id = $1;

-- name: GetSMTPForwardDestinationByRef :one
SELECT *
FROM smtp_forward_destinations
WHERE tenant_id = sqlc.arg('tenant_id')
  AND destination_ref = sqlc.arg('destination_ref');

-- name: GetVerifiedSMTPForwardDestinationByRef :one
-- Hot path: used only after an SMTP_FORWARD rule matches.
SELECT *
FROM smtp_forward_destinations
WHERE tenant_id = sqlc.arg('tenant_id')
  AND destination_ref = sqlc.arg('destination_ref')
  AND verification_status = 'verified';

-- name: ListSMTPForwardDestinationsByTenant :many
SELECT
    destination.*,
    COALESCE(job.status, 'unavailable')::text AS delivery_status,
    job.sent_at
FROM smtp_forward_destinations AS destination
LEFT JOIN LATERAL (
    SELECT id, status, sent_at, created_at
    FROM system_mail_jobs
    WHERE resource_type = 'smtp_forward_destination'
      AND resource_id = destination.id::text
    ORDER BY created_at DESC, id DESC
    LIMIT 1
) AS job ON TRUE
WHERE destination.tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(destination.destination_ref) > lower(sqlc.arg('after_destination_ref')::text)
      OR (
          lower(destination.destination_ref) = lower(sqlc.arg('after_destination_ref')::text)
          AND destination.id > sqlc.arg('after_id')::uuid
      )
  )
ORDER BY lower(destination.destination_ref), destination.id
LIMIT sqlc.arg('limit');

-- name: ListSMTPForwardDestinationsByTenantReverse :many
SELECT
    destination.*,
    COALESCE(job.status, 'unavailable')::text AS delivery_status,
    job.sent_at
FROM smtp_forward_destinations AS destination
LEFT JOIN LATERAL (
    SELECT id, status, sent_at, created_at
    FROM system_mail_jobs
    WHERE resource_type = 'smtp_forward_destination'
      AND resource_id = destination.id::text
    ORDER BY created_at DESC, id DESC
    LIMIT 1
) AS job ON TRUE
WHERE destination.tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(destination.destination_ref) < lower(sqlc.arg('before_destination_ref')::text)
      OR (
          lower(destination.destination_ref) = lower(sqlc.arg('before_destination_ref')::text)
          AND destination.id < sqlc.arg('before_id')::uuid
      )
  )
ORDER BY lower(destination.destination_ref) DESC, destination.id DESC
LIMIT sqlc.arg('limit');

-- name: DeleteSMTPForwardDestinationByTenant :one
DELETE FROM smtp_forward_destinations
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: LockSMTPForwardDestinationByTenant :one
SELECT *
FROM smtp_forward_destinations
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
FOR UPDATE;

-- name: VerifySMTPForwardDestinationByEmail :one
-- Confirmation by email marks the destination verified without a platform
-- override, so the reason and principal columns stay empty.
UPDATE smtp_forward_destinations
SET
    verification_status = 'verified',
    verification_method = 'email',
    verified_at = CURRENT_TIMESTAMP,
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
  AND verification_status = 'pending'
RETURNING *;

-- name: VerifySMTPForwardDestinationByPlatform :one
UPDATE smtp_forward_destinations
SET verification_status = 'verified',
    verification_method = 'platform_override',
    verified_at = CURRENT_TIMESTAMP,
    verified_by_principal_id = sqlc.arg('principal_id'),
    verification_reason = sqlc.arg('reason'),
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
  AND verification_status = 'pending'
RETURNING *;
