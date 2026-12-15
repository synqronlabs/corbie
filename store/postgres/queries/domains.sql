-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: CreateDomain :one
INSERT INTO domains (tenant_id, domain_name, verification_token, dmarc_report_address)
SELECT sqlc.arg('tenant_id')::uuid,
       sqlc.arg('domain_name')::text,
       sqlc.arg('verification_token')::text,
       sqlc.narg('dmarc_report_address')::text
WHERE EXISTS (
    SELECT 1
    FROM tenants
    WHERE id = sqlc.arg('tenant_id')::uuid
      AND status = 'active'
)
RETURNING *;

-- name: CreateInboundOnlyDomain :one
INSERT INTO domains (tenant_id, domain_name, verification_token, sending_enabled)
SELECT sqlc.arg('tenant_id')::uuid,
       sqlc.arg('domain_name')::text,
       sqlc.arg('verification_token')::text,
       FALSE
WHERE EXISTS (
    SELECT 1
    FROM tenants
    WHERE id = sqlc.arg('tenant_id')::uuid
      AND status = 'active'
)
RETURNING *;

-- name: PromoteDomainForSending :one
UPDATE domains
SET sending_enabled = TRUE,
    dmarc_report_address = sqlc.narg('dmarc_report_address')::text,
    spf_verified = FALSE,
    dkim_active_verified = FALSE,
    dkim_staging_verified = FALSE,
    dkim_verified = FALSE,
    dmarc_verified = FALSE,
    dns_last_checked_at = NULL,
    status = 'pending'
WHERE id = sqlc.arg('id')::uuid
  AND tenant_id = sqlc.arg('tenant_id')::uuid
  AND sending_enabled = FALSE
RETURNING *;

-- name: DemoteDomainFromSending :one
-- Switches sending off and returns the domain to how an inbound-only domain starts, so switching it
-- on again goes through PromoteDomainForSending with fresh keys on the default selector.
UPDATE domains
SET sending_enabled = FALSE,
    dmarc_report_address = NULL,
    spf_verified = FALSE,
    dkim_active_verified = FALSE,
    dkim_staging_verified = FALSE,
    dkim_verified = FALSE,
    dmarc_verified = FALSE,
    dns_last_checked_at = NULL,
    status = 'pending',
    dkim_active_selector = 's1',
    dkim_rotation_requested_at = NULL,
    dkim_rotation_published_at = NULL
WHERE id = sqlc.arg('id')::uuid
  AND tenant_id = sqlc.arg('tenant_id')::uuid
  AND sending_enabled = TRUE
RETURNING *;

-- name: GetDomainByTenantForUpdate :one
SELECT * FROM domains
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
FOR UPDATE;

-- name: GetDomainByTenantForPublish :one
-- Holds the domain while its DKIM keys and platform records are written, so switching its sending
-- off (GetDomainByTenantForUpdate) waits for the writes and its cleanup runs after them.
SELECT * FROM domains
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
FOR SHARE;

-- name: GetDomainForPublish :one
-- The scheduler's form of GetDomainByTenantForPublish, for the provision and DKIM rotation jobs.
SELECT * FROM domains
WHERE id = $1
FOR SHARE;

-- name: GetDomain :one
SELECT * FROM domains
WHERE id = $1;

-- name: GetDomainByTenant :one
SELECT * FROM domains
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id');

-- name: LockTenantForDomainCreate :one
SELECT id
FROM tenants
WHERE id = $1
FOR UPDATE;

-- name: GetDomainByName :one
SELECT * FROM domains
WHERE tenant_id = $1 AND domain_name = $2;

-- name: ListDomainSendingReadinessByTenant :many
SELECT domain_name, sending_enabled, status, dkim_verified
FROM domains
WHERE tenant_id = $1;

-- name: GetDomainByVerificationToken :one
SELECT * FROM domains
WHERE verification_token = $1;

-- name: ListDomainsByTenant :many
SELECT * FROM domains
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(domain_name) > lower(sqlc.arg('after_domain_name')::text)
      OR (
          lower(domain_name) = lower(sqlc.arg('after_domain_name')::text)
          AND id > sqlc.arg('after_id')::uuid
      )
  )
ORDER BY lower(domain_name), id
LIMIT sqlc.arg('limit');

-- name: ListFilteredDomainsByTenant :many
SELECT * FROM domains
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      sqlc.narg('search_pattern')::text IS NULL
      OR lower(domain_name) LIKE sqlc.narg('search_pattern')::text ESCAPE '\'
  )
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status')::text)
  AND (sqlc.narg('spf_verified')::boolean IS NULL OR spf_verified = sqlc.narg('spf_verified')::boolean)
  AND (sqlc.narg('dkim_verified')::boolean IS NULL OR dkim_verified = sqlc.narg('dkim_verified')::boolean)
  AND (sqlc.narg('dmarc_verified')::boolean IS NULL OR dmarc_verified = sqlc.narg('dmarc_verified')::boolean)
  AND (sqlc.narg('sending_enabled')::boolean IS NULL OR sending_enabled = sqlc.narg('sending_enabled')::boolean)
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(domain_name) > lower(sqlc.arg('after_domain_name')::text)
      OR (
          lower(domain_name) = lower(sqlc.arg('after_domain_name')::text)
          AND id > sqlc.arg('after_id')::uuid
      )
  )
ORDER BY lower(domain_name), id
LIMIT sqlc.arg('limit');

-- name: ListDomainsForTenantDNSDeprovision :many
SELECT * FROM domains
WHERE tenant_id = $1
  AND sending_enabled = TRUE
ORDER BY id;

-- name: ListDomains :many
SELECT d.*
FROM domains d
JOIN tenants t ON t.id = d.tenant_id
WHERE t.status = 'active'
  AND d.sending_enabled = TRUE
ORDER BY d.tenant_id, d.domain_name, d.id;

-- name: UpdateDomainVerification :one
UPDATE domains
SET spf_verified   = sqlc.arg('spf_verified'),
    dkim_active_verified = sqlc.arg('dkim_active_verified'),
    dkim_staging_verified = sqlc.arg('dkim_staging_verified'),
    dkim_verified  = sqlc.arg('dkim_verified'),
    dmarc_verified = sqlc.arg('dmarc_verified'),
    status         = sqlc.arg('status'),
    dns_last_checked_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  -- Only the state the verifier checked: a result read before sending was switched off, the
  -- report address replaced, or another check recorded never overwrites what came after.
  AND sending_enabled
  AND dmarc_report_address IS NOT DISTINCT FROM sqlc.narg('checked_report_address')::text
  AND dns_last_checked_at IS NOT DISTINCT FROM sqlc.narg('checked_at')::timestamptz
RETURNING *;

-- name: UpdateDomainDMARCReportAddress :one
UPDATE domains
SET dmarc_report_address = sqlc.narg('dmarc_report_address')::text,
    dmarc_verified = FALSE,
    status = CASE
        WHEN status = 'verified' THEN 'suspended'
        WHEN status = 'suspended' THEN 'suspended'
        ELSE 'pending'
    END
WHERE id = sqlc.arg('id')::uuid
RETURNING *;

-- name: UpdateDomainDMARCReportAddressByTenant :one
UPDATE domains
SET dmarc_report_address = sqlc.narg('dmarc_report_address')::text,
    dmarc_verified = FALSE,
    status = CASE
        WHEN status IN ('verified', 'suspended') THEN 'suspended'
        ELSE 'pending'
    END
WHERE id = sqlc.arg('id')::uuid
  AND tenant_id = sqlc.arg('tenant_id')::uuid
RETURNING *;

-- name: RequestDomainDKIMRotation :one
-- A workspace asks to rotate a verified sending domain's DKIM key now. It is refused while a
-- rotation is in progress and until cooldown_before: the previous key stays published as the
-- standby, and mail signed with it may still be in delivery (store/postgres/migrations/00011_dkim_rotation.sql).
UPDATE domains
SET dkim_rotation_requested_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
  AND status = 'verified'
  AND sending_enabled
  AND dkim_rotation_requested_at IS NULL
  AND dkim_rotated_at <= sqlc.arg('cooldown_before')
RETURNING *;

-- name: RequestDueDKIMRotations :execrows
-- The scheduled rotation: every verified sending domain whose active key is older than due_before.
UPDATE domains
SET dkim_rotation_requested_at = CURRENT_TIMESTAMP
WHERE status = 'verified'
  AND sending_enabled
  AND dkim_rotation_requested_at IS NULL
  AND dkim_rotated_at <= sqlc.arg('due_before');

-- name: ListDomainsAwaitingDKIMRotationKey :many
-- Rotations asked for whose new standby key is not yet stored and published.
SELECT *
FROM domains
WHERE dkim_rotation_requested_at IS NOT NULL
  AND dkim_rotation_published_at IS NULL
  AND sending_enabled
ORDER BY dkim_rotation_requested_at, id;

-- name: MarkDomainDKIMRotationPublished :execrows
-- The new standby key is stored and published; the standby is unverified until DNS serves it.
UPDATE domains
SET dkim_rotation_published_at = CURRENT_TIMESTAMP,
    dkim_staging_verified = FALSE
WHERE id = sqlc.arg('id')
  AND dkim_rotation_requested_at = sqlc.arg('requested_at')
  AND dkim_rotation_published_at IS NULL;

-- name: CompleteDomainDKIMRotation :one
-- The new standby key verified: it becomes the active selector, and the old active key stays
-- published as the standby. It applies only to the rotation and selector the caller read.
UPDATE domains
SET dkim_active_selector = sqlc.arg('new_active_selector'),
    dkim_rotated_at = CURRENT_TIMESTAMP,
    dkim_rotation_requested_at = NULL,
    dkim_rotation_published_at = NULL,
    dkim_active_verified = TRUE,
    dkim_staging_verified = sqlc.arg('old_active_verified')
WHERE id = sqlc.arg('id')
  AND dkim_active_selector IS NOT DISTINCT FROM sqlc.narg('old_active_selector')
  AND dkim_rotation_published_at = sqlc.arg('published_at')
RETURNING *;

-- name: DeleteDomain :exec
DELETE FROM domains
WHERE id = $1;
