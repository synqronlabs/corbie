-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: EnqueueSecretCleanup :exec
INSERT INTO secret_cleanup_jobs (vault_path, resource_kind, available_at)
VALUES (sqlc.arg('vault_path'), sqlc.arg('resource_kind'), sqlc.arg('available_at'))
ON CONFLICT (vault_path) DO UPDATE SET
    resource_kind = EXCLUDED.resource_kind,
    status = 'pending',
    available_at = LEAST(secret_cleanup_jobs.available_at, EXCLUDED.available_at),
    locked_at = NULL,
    updated_at = CURRENT_TIMESTAMP;

-- name: CancelSecretCleanup :exec
DELETE FROM secret_cleanup_jobs
WHERE vault_path = $1;

-- name: ClaimNextSecretCleanup :one
WITH candidate AS (
    SELECT vault_path
    FROM secret_cleanup_jobs
    WHERE (
            status = 'pending'
            AND available_at <= CURRENT_TIMESTAMP
          )
       OR (
            status = 'running'
            AND locked_at < CURRENT_TIMESTAMP - INTERVAL '15 minutes'
          )
    ORDER BY available_at, created_at, vault_path
    FOR UPDATE SKIP LOCKED
    LIMIT 1
)
UPDATE secret_cleanup_jobs job
SET status = 'running',
    locked_at = CURRENT_TIMESTAMP,
    attempt_count = job.attempt_count + 1,
    updated_at = CURRENT_TIMESTAMP
FROM candidate
WHERE job.vault_path = candidate.vault_path
RETURNING job.*;

-- name: CompleteSecretCleanup :exec
DELETE FROM secret_cleanup_jobs
WHERE vault_path = $1;

-- name: RetrySecretCleanup :exec
UPDATE secret_cleanup_jobs
SET status = 'pending',
    available_at = CURRENT_TIMESTAMP + LEAST(attempt_count, 10) * INTERVAL '1 minute',
    locked_at = NULL,
    last_error = sqlc.arg('last_error'),
    updated_at = CURRENT_TIMESTAMP
WHERE vault_path = sqlc.arg('vault_path');
