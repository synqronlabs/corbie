-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- Queries for the system mail queue. Every producer enqueues from inside the
-- transaction that changed the state it reports, so a notice can never describe
-- a change that was rolled back, and a failure to queue one can never fail the
-- change itself when the caller uses a savepoint or ignores the conflict.

-- name: EnqueueSystemMailJob :one
-- Returns no row when this kind and dedupe key were already scheduled. The
-- conflict is the idempotency the queue relies on: a producer that retries, or a
-- sweep that re-observes the same finding, cannot schedule a second message.
-- available_at may be set to hold a message for a later moment, which a
-- date-driven kind such as a trial-ending reminder needs; omitting it queues the
-- message now.
INSERT INTO system_mail_jobs (
    kind,
    dedupe_key,
    tenant_id,
    tenant_slug,
    recipient,
    payload,
    resource_type,
    resource_id,
    max_attempts,
    available_at
) VALUES (
    sqlc.arg('kind'),
    sqlc.arg('dedupe_key'),
    sqlc.narg('tenant_id'),
    sqlc.narg('tenant_slug'),
    sqlc.arg('recipient'),
    sqlc.arg('payload'),
    sqlc.narg('resource_type'),
    sqlc.narg('resource_id'),
    sqlc.arg('max_attempts'),
    COALESCE(sqlc.narg('available_at')::timestamptz, CURRENT_TIMESTAMP)
)
ON CONFLICT (kind, dedupe_key) DO NOTHING
RETURNING *;

-- name: ClaimNextSystemMailJob :one
-- There is deliberately no tenant-status predicate here. The notices that matter
-- most report a suspension, and a queue that skipped suspended tenants could
-- never deliver them.
WITH candidate AS (
    SELECT job.id
    FROM system_mail_jobs AS job
    WHERE (
        job.status IN ('queued', 'retry')
        OR (job.status = 'sending' AND job.locked_at < sqlc.arg('stale_before'))
    )
      AND job.available_at <= CURRENT_TIMESTAMP
      AND job.attempt_count < job.max_attempts
    ORDER BY job.available_at, job.created_at, job.id
    FOR UPDATE SKIP LOCKED
    LIMIT 1
)
UPDATE system_mail_jobs AS job
SET status = 'sending',
    attempt_count = job.attempt_count + 1,
    locked_at = CURRENT_TIMESTAMP,
    last_error_category = NULL,
    updated_at = CURRENT_TIMESTAMP
FROM candidate
WHERE job.id = candidate.id
RETURNING job.*;

-- name: RenewSystemMailJobLease :one
-- Ownership is re-proven immediately before the send, and the lease is renewed
-- in the same statement. A worker that lost the job to a reclaim after claiming
-- it gets no row and must not send, which is what stops a duplicate delivery
-- when a slow send outlives its lease.
UPDATE system_mail_jobs
SET locked_at = CURRENT_TIMESTAMP,
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND status = 'sending'
  AND attempt_count = sqlc.arg('attempt_count')
RETURNING id;

-- name: SetSystemMailJobToken :one
UPDATE system_mail_jobs
SET token_hash = sqlc.arg('token_hash'),
    token_expires_at = sqlc.arg('token_expires_at'),
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND status = 'sending'
  AND attempt_count = sqlc.arg('attempt_count')
RETURNING *;

-- name: CompleteSystemMailJob :one
UPDATE system_mail_jobs
SET status = 'sent',
    locked_at = NULL,
    sent_at = CURRENT_TIMESTAMP,
    last_error_category = NULL,
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND status = 'sending'
  AND attempt_count = sqlc.arg('attempt_count')
RETURNING *;

-- name: RetrySystemMailJob :one
-- A retry clears the token, because the delivery that carried it failed and the
-- next attempt mints a fresh one.
UPDATE system_mail_jobs
SET status = 'retry',
    token_hash = NULL,
    token_expires_at = NULL,
    locked_at = NULL,
    available_at = sqlc.arg('available_at'),
    last_error_category = sqlc.arg('last_error_category'),
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND status = 'sending'
  AND attempt_count = sqlc.arg('attempt_count')
RETURNING *;

-- name: FailSystemMailJob :one
UPDATE system_mail_jobs
SET status = 'failed',
    token_hash = NULL,
    token_expires_at = NULL,
    locked_at = NULL,
    last_error_category = sqlc.arg('last_error_category'),
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND status = 'sending'
  AND attempt_count = sqlc.arg('attempt_count')
RETURNING *;

-- name: CancelPendingSystemMailJobsByResource :exec
-- Cancels notices still waiting for a resource that no longer needs them, such
-- as a destination that was verified by another path while its reminder queued.
UPDATE system_mail_jobs
SET status = 'cancelled',
    token_hash = NULL,
    token_expires_at = NULL,
    locked_at = NULL,
    updated_at = CURRENT_TIMESTAMP
WHERE resource_type = sqlc.arg('resource_type')
  AND resource_id = sqlc.arg('resource_id')
  AND status IN ('queued', 'retry');

-- name: ClearSystemMailJobTokensByResource :exec
-- A newer request makes every earlier confirmation link for the resource useless,
-- including one already sent, so the token is cleared wherever it still exists.
UPDATE system_mail_jobs
SET token_hash = NULL,
    token_expires_at = NULL,
    updated_at = CURRENT_TIMESTAMP
WHERE resource_type = sqlc.arg('resource_type')
  AND resource_id = sqlc.arg('resource_id')
  AND token_hash IS NOT NULL;

-- name: GetSystemMailJobByTokenHash :one
SELECT *
FROM system_mail_jobs
WHERE token_hash = sqlc.arg('token_hash');

-- name: ConsumeSystemMailJobToken :one
-- A token is spent exactly once, and expiry is part of the predicate rather
-- than a check the caller could skip: clearing the hash in the statement that
-- returns the row keeps a concurrent or replayed confirmation from using it
-- twice, and an expired token yields no row at all.
UPDATE system_mail_jobs
SET token_hash = NULL,
    token_expires_at = NULL,
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg('id')
  AND token_hash = sqlc.arg('token_hash')
  AND token_expires_at > CURRENT_TIMESTAMP
RETURNING *;

-- name: GetLatestSystemMailJobByResource :one
SELECT *
FROM system_mail_jobs
WHERE resource_type = sqlc.arg('resource_type')
  AND resource_id = sqlc.arg('resource_id')
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: CountRecentSystemMailJobsByTenant :one
-- Rate limits a kind per tenant, so a burst of triggering events cannot turn
-- into a burst of mail to one owner.
SELECT count(*)::bigint AS job_count
FROM system_mail_jobs
WHERE tenant_id = sqlc.arg('tenant_id')
  AND kind = sqlc.arg('kind')
  AND created_at >= sqlc.arg('created_after');

-- name: ListSystemMailJobsForTenant :many
SELECT *
FROM system_mail_jobs
WHERE tenant_id = sqlc.arg('tenant_id')
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('row_limit');
