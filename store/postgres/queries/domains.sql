-- name: CreateDomain :one
INSERT INTO domains (tenant_id, domain_name, verification_token, dmarc_report_address)
SELECT sqlc.arg('tenant_id')::uuid,
       sqlc.arg('domain_name')::text,
       sqlc.arg('verification_token')::text,
       sqlc.narg('dmarc_report_address')::text
WHERE EXISTS (
    SELECT 1
    FROM tenant_identity_states
    JOIN tenants ON tenants.id = tenant_identity_states.tenant_id
    WHERE tenant_id = sqlc.arg('tenant_id')::uuid
      AND provisioning_state NOT IN ('deleting', 'deleted')
      AND tenants.status = 'active'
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
    FROM tenant_identity_states
    JOIN tenants ON tenants.id = tenant_identity_states.tenant_id
    WHERE tenant_id = sqlc.arg('tenant_id')::uuid
      AND provisioning_state NOT IN ('deleting', 'deleted')
      AND tenants.status = 'active'
)
RETURNING *;

-- name: PromoteDomainForSending :one
UPDATE domains
SET sending_enabled = TRUE,
    dmarc_report_address = sqlc.narg('dmarc_report_address')::text,
    spf_verified = FALSE,
    dkim_mxr1_verified = FALSE,
    dkim_mxr2_verified = FALSE,
    dkim_verified = FALSE,
    dmarc_verified = FALSE,
    dns_last_checked_at = NULL,
    status = 'pending'
WHERE id = sqlc.arg('id')::uuid
  AND tenant_id = sqlc.arg('tenant_id')::uuid
  AND sending_enabled = FALSE
RETURNING *;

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
WHERE tenant_id = $1
  AND sending_enabled = TRUE
ORDER BY id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListFilteredDomainsByTenant :many
SELECT * FROM domains
WHERE tenant_id = sqlc.arg('tenant_id')
  AND sending_enabled = TRUE
  AND (
      sqlc.narg('search_pattern')::text IS NULL
      OR lower(domain_name) LIKE sqlc.narg('search_pattern')::text ESCAPE '\'
  )
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status')::text)
  AND (
      sqlc.narg('spf_verified')::boolean IS NULL
      OR spf_verified = sqlc.narg('spf_verified')::boolean
  )
  AND (
      sqlc.narg('dkim_verified')::boolean IS NULL
      OR dkim_verified = sqlc.narg('dkim_verified')::boolean
  )
  AND (
      sqlc.narg('dmarc_verified')::boolean IS NULL
      OR dmarc_verified = sqlc.narg('dmarc_verified')::boolean
  )
ORDER BY id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListDomainsByTenantV2 :many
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

-- name: ListFilteredDomainsByTenantV2 :many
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
SET spf_verified   = $2,
    dkim_mxr1_verified = $3,
    dkim_mxr2_verified = $4,
    dkim_verified  = $3 AND $4,
    dmarc_verified = $5,
    status         = $6,
    dns_last_checked_at = CURRENT_TIMESTAMP
WHERE id = $1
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

-- name: UpdateDomainDKIMSelector :one
UPDATE domains
SET dkim_active_selector = $2
WHERE id = $1
RETURNING *;

-- name: DeleteDomain :exec
DELETE FROM domains
WHERE id = $1;
