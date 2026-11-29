-- name: ListSubmissionListenerDomainGrants :many
SELECT
    g.tenant_id,
    g.listener_id,
    g.domain_id,
    g.subdomain_scope,
    g.created_at,
    d.domain_name,
    d.status AS domain_status
FROM submission_listener_domain_grants g
JOIN domains d ON d.id = g.domain_id
WHERE g.listener_id = $1
ORDER BY d.domain_name, d.id;

-- name: ListDomainSubmissionListenerGrants :many
SELECT
    g.tenant_id,
    g.listener_id,
    g.domain_id,
    g.subdomain_scope,
    g.created_at,
    l.display_name AS listener_display_name,
    l.listener_type,
    l.stream_type,
    d.status AS domain_status
FROM submission_listener_domain_grants g
JOIN listeners l ON l.id = g.listener_id
JOIN domains d ON d.id = g.domain_id
WHERE g.domain_id = sqlc.arg('domain_id')
ORDER BY lower(l.display_name), l.id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListDomainSubmissionListenerGrantsV2 :many
SELECT
    g.tenant_id,
    g.listener_id,
    g.domain_id,
    g.subdomain_scope,
    g.created_at,
    l.display_name AS listener_display_name,
    l.listener_type,
    l.stream_type,
    d.status AS domain_status
FROM submission_listener_domain_grants g
JOIN listeners l ON l.id = g.listener_id
JOIN domains d ON d.id = g.domain_id
WHERE g.domain_id = sqlc.arg('domain_id')
  AND g.tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(l.display_name) > lower(sqlc.arg('after_display_name')::text)
      OR (
          lower(l.display_name) = lower(sqlc.arg('after_display_name')::text)
          AND l.id > sqlc.arg('after_id')::uuid
      )
  )
ORDER BY lower(l.display_name), l.id
LIMIT sqlc.arg('limit');

-- name: CreateSubmissionListenerDomainGrant :one
INSERT INTO submission_listener_domain_grants (
    tenant_id,
    listener_id,
    domain_id,
    subdomain_scope
)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: DeleteSubmissionListenerDomainGrants :exec
DELETE FROM submission_listener_domain_grants
WHERE listener_id = $1;

-- name: GetDomainForSendingPolicyUpdate :one
SELECT * FROM domains
WHERE id = $1
  AND sending_enabled = TRUE
FOR KEY SHARE;

-- name: GetListenerForSendingPolicyUpdate :one
SELECT * FROM listeners
WHERE id = $1
FOR UPDATE;
