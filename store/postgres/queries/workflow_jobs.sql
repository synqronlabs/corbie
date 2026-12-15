-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- The durable workflow queue the scheduler drains. Copied from mxRaven's
-- control_plane_identity.sql, the only file that held them, without the
-- identity-provider job types.

-- name: EnqueueWorkflowJob :one
INSERT INTO workflow_jobs (
    tenant_id,
    job_type,
    status,
    payload,
    max_attempts,
    available_at,
    resource_type,
    resource_id,
    dedupe_key,
    trigger_source
)
VALUES (
    sqlc.narg('tenant_id'),
    sqlc.arg('job_type'),
    'pending',
    COALESCE(sqlc.narg('payload'), '{}'::jsonb),
    COALESCE(sqlc.narg('max_attempts'), 25),
    COALESCE(sqlc.narg('available_at'), CURRENT_TIMESTAMP),
    sqlc.narg('resource_type'),
    sqlc.narg('resource_id'),
    sqlc.arg('dedupe_key'),
    COALESCE(sqlc.narg('trigger_source'), 'api')
)
ON CONFLICT (job_type, dedupe_key)
WHERE dedupe_key IS NOT NULL
  AND (
      status IN ('pending', 'running')
      OR (status = 'failed' AND attempt_count < max_attempts)
  )
DO UPDATE
SET
    tenant_id = COALESCE(EXCLUDED.tenant_id, workflow_jobs.tenant_id),
    status = CASE
        WHEN workflow_jobs.status = 'failed' AND EXCLUDED.trigger_source <> 'periodic' THEN 'pending'
        ELSE workflow_jobs.status
    END,
    payload = EXCLUDED.payload,
    attempt_count = CASE
        WHEN workflow_jobs.status = 'failed' AND EXCLUDED.trigger_source <> 'periodic' THEN 0
        ELSE workflow_jobs.attempt_count
    END,
    max_attempts = GREATEST(workflow_jobs.max_attempts, EXCLUDED.max_attempts),
    available_at = CASE
        WHEN EXCLUDED.trigger_source = 'periodic' THEN workflow_jobs.available_at
        ELSE LEAST(workflow_jobs.available_at, EXCLUDED.available_at)
    END,
    resource_type = COALESCE(EXCLUDED.resource_type, workflow_jobs.resource_type),
    resource_id = COALESCE(EXCLUDED.resource_id, workflow_jobs.resource_id),
    trigger_source = EXCLUDED.trigger_source,
    locked_at = CASE
        WHEN workflow_jobs.status = 'failed' AND EXCLUDED.trigger_source <> 'periodic' THEN NULL
        ELSE workflow_jobs.locked_at
    END,
    locked_by = CASE
        WHEN workflow_jobs.status = 'failed' AND EXCLUDED.trigger_source <> 'periodic' THEN NULL
        ELSE workflow_jobs.locked_by
    END,
    completed_at = NULL,
    updated_at = CURRENT_TIMESTAMP
RETURNING *;

-- name: ListRunnableWorkflowJobs :many
-- A workspace's jobs run while it is active or closing: closure needs its DNS
-- deprovisioning jobs. Holds are separate rows and do not stop background work.
-- Platform jobs (no workspace) always run.
SELECT w.*
FROM workflow_jobs w
LEFT JOIN tenants t ON t.id = w.tenant_id
WHERE w.attempt_count < w.max_attempts
  AND (
      (w.status IN ('pending', 'failed') AND w.available_at <= CURRENT_TIMESTAMP)
      OR (
          w.status = 'running'
          AND (w.locked_at IS NULL OR w.locked_at <= sqlc.arg('stale_locked_before'))
      )
  )
  AND (
      w.tenant_id IS NULL
      OR t.status IN ('active', 'closing')
  )
ORDER BY w.available_at, w.created_at, w.id
LIMIT sqlc.arg('limit');

-- name: StartWorkflowJob :one
UPDATE workflow_jobs
SET
    status = 'running',
    attempt_count = attempt_count + 1,
    locked_at = CURRENT_TIMESTAMP,
    locked_by = $2,
    updated_at = CURRENT_TIMESTAMP
WHERE id = $1
  AND attempt_count < max_attempts
  AND (
      (status IN ('pending', 'failed') AND available_at <= CURRENT_TIMESTAMP)
      OR (
          status = 'running'
          AND (locked_at IS NULL OR locked_at <= sqlc.arg('stale_locked_before'))
      )
  )
RETURNING *;

-- name: CompleteWorkflowJob :one
UPDATE workflow_jobs
SET
    status = 'succeeded',
    completed_at = CURRENT_TIMESTAMP,
    locked_at = NULL,
    locked_by = NULL,
    last_error = NULL,
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND attempt_count = sqlc.arg('attempt_count')
RETURNING *;

-- name: FailWorkflowJob :one
UPDATE workflow_jobs
SET
    status = 'failed',
    available_at = sqlc.arg('available_at'),
    locked_at = NULL,
    locked_by = NULL,
    last_error = sqlc.narg('last_error'),
    completed_at = NULL,
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND attempt_count = sqlc.arg('attempt_count')
RETURNING *;

-- name: WorkflowJobOutstanding :one
-- Whether a deduplicated job is still to run or running: pending, running, or failed with attempts
-- left, the states EnqueueWorkflowJob folds a new request into.
SELECT EXISTS (
    SELECT 1 FROM workflow_jobs
    WHERE job_type = sqlc.arg('job_type')
      AND dedupe_key = sqlc.arg('dedupe_key')
      AND (status IN ('pending', 'running') OR (status = 'failed' AND attempt_count < max_attempts))
)::boolean;

-- name: FailAbandonedWorkflowJobs :execrows
-- Ends a job whose final attempt lost its worker: its lease has expired and it has no attempt left,
-- so no worker can claim it again. It fails as an exhausted job does, so it stops counting as
-- outstanding and stops absorbing new requests. A job whose lease is still held is left alone.
UPDATE workflow_jobs
SET
    status = 'failed',
    locked_at = NULL,
    locked_by = NULL,
    last_error = 'the final attempt lost its worker before it finished',
    updated_at = CURRENT_TIMESTAMP
WHERE status = 'running'
  AND attempt_count >= max_attempts
  AND (locked_at IS NULL OR locked_at <= sqlc.arg('stale_locked_before'));
