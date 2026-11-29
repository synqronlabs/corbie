-- name: CreateAutoReplyTemplate :one
INSERT INTO auto_reply_templates (
    tenant_id,
    template_ref,
    display_name,
    from_address,
    subject,
    text_body,
    html_body,
    headers
)
VALUES ($1, $2, $3, $4, $5, $6, $7, COALESCE($8, '[]'::jsonb))
RETURNING *;

-- name: GetAutoReplyTemplate :one
SELECT * FROM auto_reply_templates
WHERE id = $1;

-- name: GetAutoReplyTemplateByTenant :one
SELECT * FROM auto_reply_templates
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id');

-- name: GetAutoReplyTemplateByRef :one
-- Hot path: used by the MTA listener to resolve template_ref.
SELECT * FROM auto_reply_templates
WHERE tenant_id = $1 AND template_ref = $2;

-- name: ListAutoReplyTemplatesByTenant :many
SELECT * FROM auto_reply_templates
WHERE tenant_id = $1
ORDER BY id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListAutoReplyTemplatesByTenantV2 :many
SELECT * FROM auto_reply_templates
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(template_ref) > lower(sqlc.arg('after_template_ref')::text)
      OR (
          lower(template_ref) = lower(sqlc.arg('after_template_ref')::text)
          AND id > sqlc.arg('after_id')::uuid
      )
  )
ORDER BY lower(template_ref), id
LIMIT sqlc.arg('limit');

-- name: ListAutoReplyTemplatesByTenantV2Reverse :many
SELECT * FROM auto_reply_templates
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
      NOT sqlc.arg('has_cursor')::boolean
      OR lower(template_ref) < lower(sqlc.arg('before_template_ref')::text)
      OR (lower(template_ref) = lower(sqlc.arg('before_template_ref')::text) AND id < sqlc.arg('before_id')::uuid)
  )
ORDER BY lower(template_ref) DESC, id DESC
LIMIT sqlc.arg('limit');

-- name: LockTenantForAutoReplyTemplateCreate :one
SELECT id
FROM tenants
WHERE id = $1
FOR UPDATE;

-- name: UpdateAutoReplyTemplate :one
UPDATE auto_reply_templates
SET display_name = $2,
    from_address = $3,
    subject = $4,
    text_body = $5,
    html_body = $6,
    headers = COALESCE($7, '[]'::jsonb)
WHERE id = $1
RETURNING *;

-- name: UpdateAutoReplyTemplateByTenant :one
UPDATE auto_reply_templates
SET display_name = sqlc.arg('display_name'),
    from_address = sqlc.arg('from_address'),
    subject = sqlc.arg('subject'),
    text_body = sqlc.narg('text_body'),
    html_body = sqlc.narg('html_body'),
    headers = COALESCE(sqlc.arg('headers'), '[]'::jsonb)
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: SetAutoReplyTemplateActive :one
UPDATE auto_reply_templates
SET is_active = $2
WHERE id = $1
RETURNING *;

-- name: SetAutoReplyTemplateActiveByTenant :one
UPDATE auto_reply_templates
SET is_active = sqlc.arg('is_active')
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: DeleteAutoReplyTemplate :exec
DELETE FROM auto_reply_templates
WHERE id = $1;

-- name: DeleteAutoReplyTemplateByTenant :one
DELETE FROM auto_reply_templates
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;
