-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: LockListenerForScriptMutation :one
-- Serializes revision numbering, publication, and retention per listener.
SELECT * FROM listeners
WHERE id = sqlc.arg('id')
  AND tenant_id = sqlc.arg('tenant_id')
FOR UPDATE;

-- name: NextListenerScriptRevision :one
SELECT (COALESCE(MAX(revision), 0) + 1)::int AS revision
FROM listener_scripts
WHERE listener_id = $1;

-- name: CreateListenerScriptRevision :one
INSERT INTO listener_scripts (
    listener_id, tenant_id, revision, source, bytecode, source_sha256,
    schema_version, dependencies, validation, created_by
) VALUES (
    sqlc.arg('listener_id'), sqlc.arg('tenant_id'), sqlc.arg('revision'), sqlc.arg('source'),
    sqlc.narg('bytecode'), sqlc.arg('source_sha256'), sqlc.arg('schema_version'),
    sqlc.arg('dependencies'), sqlc.arg('validation'), sqlc.arg('created_by')
)
RETURNING *;

-- name: GetListenerScriptRevisionByTenant :one
SELECT * FROM listener_scripts
WHERE listener_id = sqlc.arg('listener_id')
  AND tenant_id = sqlc.arg('tenant_id')
  AND revision = sqlc.arg('revision');

-- name: GetActiveListenerScriptByTenant :one
SELECT script.*
FROM listeners AS listener
JOIN listener_scripts AS script ON script.id = listener.active_script_revision_id
WHERE listener.id = sqlc.arg('listener_id')
  AND listener.tenant_id = sqlc.arg('tenant_id');

-- name: GetActiveListenerScript :one
-- Runtime hot path: the published revision a listener evaluates. The 30 s
-- runtime cache over this query is the publish propagation window.
SELECT script.id, script.listener_id, script.revision, script.bytecode, script.dependencies
FROM listeners AS listener
JOIN listener_scripts AS script ON script.id = listener.active_script_revision_id
WHERE listener.id = $1;

-- name: ListListenerScriptRevisionsByTenant :many
SELECT * FROM listener_scripts
WHERE listener_id = sqlc.arg('listener_id')
  AND tenant_id = sqlc.arg('tenant_id')
  AND (NOT sqlc.arg('has_cursor')::boolean OR revision < sqlc.arg('before_revision')::int)
ORDER BY revision DESC
LIMIT sqlc.arg('limit');

-- name: SupersedePublishedListenerScript :exec
UPDATE listener_scripts
SET status = 'superseded'
WHERE listener_id = $1
  AND status = 'published';

-- name: MarkListenerScriptPublished :one
UPDATE listener_scripts
SET status = 'published',
    published_by = sqlc.arg('published_by'),
    published_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND bytecode IS NOT NULL
RETURNING *;

-- name: SetListenerActiveScript :one
UPDATE listeners
SET active_script_revision_id = sqlc.arg('script_id')
WHERE id = sqlc.arg('listener_id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: DeleteListenerScriptDependencies :exec
DELETE FROM listener_script_dependencies
WHERE listener_id = $1;

-- name: InsertListenerScriptDependency :exec
INSERT INTO listener_script_dependencies (listener_id, tenant_id, kind, ref)
VALUES (sqlc.arg('listener_id'), sqlc.arg('tenant_id'), sqlc.arg('kind'), sqlc.arg('ref'))
ON CONFLICT DO NOTHING;

-- name: PruneListenerScriptRevisions :execrows
-- Retention keeps the newest keep_count revisions and never deletes the
-- active one.
DELETE FROM listener_scripts AS script
WHERE script.listener_id = sqlc.arg('listener_id')
  AND script.id IS DISTINCT FROM (
      SELECT listener.active_script_revision_id FROM listeners AS listener WHERE listener.id = sqlc.arg('listener_id')
  )
  AND script.revision NOT IN (
      SELECT kept.revision FROM listener_scripts AS kept
      WHERE kept.listener_id = sqlc.arg('listener_id')
      ORDER BY kept.revision DESC
      LIMIT sqlc.arg('keep_count')::int
  );

-- name: ListListenerScriptDependencies :many
SELECT kind, ref FROM listener_script_dependencies
WHERE listener_id = $1
ORDER BY kind, ref;
