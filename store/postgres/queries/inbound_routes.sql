-- name: CreateInboundRoute :one
INSERT INTO inbound_routes (tenant_id, mta_listener_id, domain_id, domain_name, inbound_verification_token)
SELECT sqlc.arg('tenant_id'), sqlc.arg('mta_listener_id'), domain.id, domain.domain_name, sqlc.arg('inbound_verification_token')
FROM domains domain
WHERE domain.tenant_id = sqlc.arg('tenant_id')
  AND domain.domain_name = sqlc.arg('domain_name')
RETURNING inbound_routes.*;

-- name: GetInboundRoute :one
SELECT * FROM inbound_routes
WHERE id = $1;

-- name: GetInboundRouteByTenant :one
SELECT * FROM inbound_routes
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id');

-- name: GetInboundRouteByDomain :one
-- Hot path: called on every inbound RCPT TO lookup.
SELECT route.*
FROM inbound_routes AS route
WHERE route.domain_name = $1
  AND route.inbound_verification_status = 'verified';

-- name: ListInboundRoutesByTenant :many
SELECT * FROM inbound_routes
WHERE tenant_id = $1
ORDER BY id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListFilteredInboundRoutesByTenant :many
SELECT * FROM inbound_routes
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      sqlc.narg('search_pattern')::text IS NULL
      OR lower(domain_name) LIKE sqlc.narg('search_pattern')::text ESCAPE '\'
  )
  AND (
      sqlc.narg('mta_listener_id')::uuid IS NULL
      OR mta_listener_id = sqlc.narg('mta_listener_id')::uuid
  )
  AND (
      sqlc.narg('domain_name')::text IS NULL
      OR domain_name = sqlc.narg('domain_name')::text
  )
  AND (
      sqlc.narg('is_verified')::boolean IS NULL
      OR is_verified = sqlc.narg('is_verified')::boolean
  )
ORDER BY id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListInboundRoutesByTenantV2 :many
SELECT * FROM inbound_routes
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

-- name: ListFilteredInboundRoutesByTenantV2 :many
SELECT * FROM inbound_routes
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      sqlc.narg('search_pattern')::text IS NULL
      OR lower(domain_name) LIKE sqlc.narg('search_pattern')::text ESCAPE '\'
  )
  AND (
      sqlc.narg('mta_listener_id')::uuid IS NULL
      OR mta_listener_id = sqlc.narg('mta_listener_id')::uuid
  )
  AND (
      sqlc.narg('domain_name')::text IS NULL
      OR domain_name = sqlc.narg('domain_name')::text
  )
  AND (
      sqlc.narg('is_verified')::boolean IS NULL
      OR is_verified = sqlc.narg('is_verified')::boolean
  )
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

-- name: LockTenantForInboundRouteCreate :one
SELECT id
FROM tenants
WHERE id = $1
FOR UPDATE;

-- name: UpdateInboundRoute :one
UPDATE inbound_routes
SET mta_listener_id = $2,
    domain_id = domain.id,
    domain_name = domain.domain_name,
    inbound_verification_token = CASE WHEN inbound_routes.domain_id <> domain.id THEN sqlc.arg('inbound_verification_token') ELSE inbound_routes.inbound_verification_token END,
    inbound_txt_verified = CASE WHEN inbound_routes.domain_id <> domain.id THEN FALSE ELSE inbound_routes.inbound_txt_verified END,
    inbound_mx_verified = CASE WHEN inbound_routes.domain_id <> domain.id THEN FALSE ELSE inbound_routes.inbound_mx_verified END,
    inbound_dns_last_checked_at = CASE WHEN inbound_routes.domain_id <> domain.id THEN NULL ELSE inbound_routes.inbound_dns_last_checked_at END,
    inbound_verification_status = CASE WHEN inbound_routes.domain_id <> domain.id THEN 'pending' ELSE inbound_routes.inbound_verification_status END
FROM domains domain
WHERE inbound_routes.id = $1
  AND domain.tenant_id = inbound_routes.tenant_id
  AND domain.domain_name = $3
RETURNING inbound_routes.*;

-- name: UpdateInboundRouteByTenant :one
UPDATE inbound_routes
SET mta_listener_id = sqlc.arg('mta_listener_id'),
    domain_id = domain.id,
    domain_name = domain.domain_name,
    inbound_verification_token = CASE WHEN inbound_routes.domain_id <> domain.id THEN sqlc.arg('inbound_verification_token') ELSE inbound_routes.inbound_verification_token END,
    inbound_txt_verified = CASE WHEN inbound_routes.domain_id <> domain.id THEN FALSE ELSE inbound_routes.inbound_txt_verified END,
    inbound_mx_verified = CASE WHEN inbound_routes.domain_id <> domain.id THEN FALSE ELSE inbound_routes.inbound_mx_verified END,
    inbound_dns_last_checked_at = CASE WHEN inbound_routes.domain_id <> domain.id THEN NULL ELSE inbound_routes.inbound_dns_last_checked_at END,
    inbound_verification_status = CASE WHEN inbound_routes.domain_id <> domain.id THEN 'pending' ELSE inbound_routes.inbound_verification_status END
FROM domains domain
WHERE inbound_routes.id = sqlc.arg('id')
  AND inbound_routes.tenant_id = sqlc.arg('tenant_id')
  AND domain.tenant_id = inbound_routes.tenant_id
  AND domain.domain_name = sqlc.arg('domain_name')
RETURNING inbound_routes.*;

-- name: ListInboundRoutesForDNSVerification :many
SELECT route.*
FROM inbound_routes route
JOIN tenants tenant ON tenant.id = route.tenant_id
WHERE tenant.status = 'active'
ORDER BY route.id;

-- name: UpdateInboundRouteDNSVerification :one
UPDATE inbound_routes
SET inbound_txt_verified = sqlc.arg('inbound_txt_verified'),
    inbound_mx_verified = sqlc.arg('inbound_mx_verified'),
    inbound_verification_status = sqlc.arg('inbound_verification_status')::varchar,
    inbound_dns_last_checked_at = CURRENT_TIMESTAMP,
    is_verified = sqlc.arg('inbound_verification_status')::varchar = 'verified'
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: SetInboundRouteVerified :one
UPDATE inbound_routes
SET is_verified = $2
WHERE id = $1
RETURNING *;

-- name: SetInboundRouteVerifiedByTenant :one
UPDATE inbound_routes
SET is_verified = sqlc.arg('is_verified')
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: DeleteInboundRoute :exec
DELETE FROM inbound_routes
WHERE id = $1;

-- name: DeleteInboundRouteByTenant :one
DELETE FROM inbound_routes
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;
