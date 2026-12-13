-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: CreateRecipientSet :one
INSERT INTO recipient_sets (tenant_id, set_ref, display_name, description)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetRecipientSet :one
SELECT * FROM recipient_sets
WHERE id = $1;

-- name: GetRecipientSetByRef :one
SELECT * FROM recipient_sets
WHERE tenant_id = $1 AND set_ref = $2;

-- name: ListRecipientSetsByTenant :many
SELECT * FROM recipient_sets
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR set_ref > sqlc.arg('after_set_ref')::text
  )
ORDER BY set_ref ASC
LIMIT sqlc.arg('limit');

-- name: ListRecipientSetsByTenantReverse :many
SELECT * FROM recipient_sets
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (NOT sqlc.arg('has_cursor')::boolean OR set_ref < sqlc.arg('before_set_ref')::text)
ORDER BY set_ref DESC
LIMIT sqlc.arg('limit');

-- name: ListFilteredRecipientSetsByTenant :many
SELECT * FROM recipient_sets
WHERE tenant_id = sqlc.arg('tenant_id')
  AND lower(set_ref || ' ' || coalesce(display_name, '') || ' ' || coalesce(description, ''))
      LIKE sqlc.arg('search_pattern')::text ESCAPE '\'
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR set_ref > sqlc.arg('after_set_ref')::text
  )
ORDER BY set_ref ASC
LIMIT sqlc.arg('limit');

-- name: ListFilteredRecipientSetsByTenantReverse :many
SELECT * FROM recipient_sets
WHERE tenant_id = sqlc.arg('tenant_id')
  AND lower(set_ref || ' ' || coalesce(display_name, '') || ' ' || coalesce(description, ''))
      LIKE sqlc.arg('search_pattern')::text ESCAPE '\'
  AND (NOT sqlc.arg('has_cursor')::boolean OR set_ref < sqlc.arg('before_set_ref')::text)
ORDER BY set_ref DESC
LIMIT sqlc.arg('limit');

-- name: UpdateRecipientSet :one
UPDATE recipient_sets
SET display_name = sqlc.narg('display_name')::text,
    description = sqlc.narg('description')::text,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND set_ref = sqlc.arg('set_ref')::text
RETURNING *;

-- name: DeleteRecipientSet :one
DELETE FROM recipient_sets
WHERE tenant_id = sqlc.arg('tenant_id')
  AND set_ref = sqlc.arg('set_ref')::text
RETURNING *;

-- name: AddRecipientSetMember :one
INSERT INTO recipient_set_members (recipient_set_id, email_address)
VALUES ($1, $2)
RETURNING *;

-- name: AddRecipientSetMembers :many
INSERT INTO recipient_set_members (recipient_set_id, email_address)
SELECT sqlc.arg('recipient_set_id'), unnest(sqlc.arg('email_addresses')::varchar[])
ON CONFLICT (recipient_set_id, email_address) DO NOTHING
RETURNING *;

-- name: ListExistingRecipientSetMembers :many
SELECT email_address
FROM recipient_set_members
WHERE recipient_set_id = sqlc.arg('recipient_set_id')
  AND email_address = ANY(sqlc.arg('email_addresses')::varchar[])
ORDER BY email_address ASC;

-- name: ListRecipientSetMembers :many
SELECT * FROM recipient_set_members
WHERE recipient_set_id = sqlc.arg('recipient_set_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR email_address > sqlc.arg('after_email_address')::text
  )
ORDER BY email_address ASC
LIMIT sqlc.arg('limit');

-- name: ListRecipientSetMembersReverse :many
SELECT * FROM recipient_set_members
WHERE recipient_set_id = sqlc.arg('recipient_set_id')
  AND (NOT sqlc.arg('has_cursor')::boolean OR email_address < sqlc.arg('before_email_address')::text)
ORDER BY email_address DESC
LIMIT sqlc.arg('limit');

-- name: ListFilteredRecipientSetMembers :many
SELECT * FROM recipient_set_members
WHERE recipient_set_id = sqlc.arg('recipient_set_id')
  AND (
      sqlc.narg('search_pattern')::text IS NULL
      OR lower(email_address) LIKE sqlc.narg('search_pattern')::text ESCAPE '\'
  )
  AND (
      sqlc.narg('added_from')::timestamptz IS NULL
      OR added_at >= sqlc.narg('added_from')::timestamptz
  )
  AND (
      sqlc.narg('added_to')::timestamptz IS NULL
      OR added_at < sqlc.narg('added_to')::timestamptz
  )
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR email_address > sqlc.arg('after_email_address')::text
  )
ORDER BY email_address ASC
LIMIT sqlc.arg('limit');

-- name: ListFilteredRecipientSetMembersReverse :many
SELECT * FROM recipient_set_members
WHERE recipient_set_id = sqlc.arg('recipient_set_id')
  AND (sqlc.narg('search_pattern')::text IS NULL OR lower(email_address) LIKE sqlc.narg('search_pattern')::text ESCAPE '\')
  AND (sqlc.narg('added_from')::timestamptz IS NULL OR added_at >= sqlc.narg('added_from')::timestamptz)
  AND (sqlc.narg('added_to')::timestamptz IS NULL OR added_at < sqlc.narg('added_to')::timestamptz)
  AND (NOT sqlc.arg('has_cursor')::boolean OR email_address < sqlc.arg('before_email_address')::text)
ORDER BY email_address DESC
LIMIT sqlc.arg('limit');

-- name: DeleteRecipientSetMemberReturning :one
DELETE FROM recipient_set_members
WHERE recipient_set_id = $1 AND email_address = $2
RETURNING *;

-- name: DeleteRecipientSetMember :one
DELETE FROM recipient_set_members member
USING recipient_sets recipient_set
WHERE member.recipient_set_id = recipient_set.id
  AND recipient_set.tenant_id = sqlc.arg('tenant_id')
  AND recipient_set.set_ref = sqlc.arg('set_ref')::text
  AND member.email_address = sqlc.arg('email_address')::text
RETURNING member.*;

-- name: DeleteRecipientSetMembers :many
DELETE FROM recipient_set_members member
USING recipient_sets recipient_set
WHERE member.recipient_set_id = recipient_set.id
  AND recipient_set.tenant_id = sqlc.arg('tenant_id')
  AND recipient_set.set_ref = sqlc.arg('set_ref')::text
  AND member.email_address = ANY(sqlc.arg('email_addresses')::text[])
RETURNING member.*;

-- name: LockTenantForRecipientSetMutation :one
SELECT id
FROM tenants
WHERE id = $1
FOR UPDATE;

-- name: CountRecipientSetMembers :one
SELECT COUNT(*)::bigint
FROM recipient_set_members
WHERE recipient_set_id = $1;

-- name: ListRecipientSetMembersByTenant :many
SELECT rs.set_ref, rsm.email_address
FROM recipient_sets rs
JOIN recipient_set_members rsm ON rsm.recipient_set_id = rs.id
WHERE rs.tenant_id = $1
ORDER BY rs.set_ref ASC, rsm.email_address ASC;
