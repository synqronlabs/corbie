// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

func TestIntegrationWorkflowJobsRunForActiveAndClosingWorkspaces(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	var active, closing uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO tenants (slug) VALUES ('active') RETURNING id`).Scan(&active))
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO tenants (slug, status, closing_at) VALUES ('closing', 'closing', now()) RETURNING id`).Scan(&closing))
	enqueue := func(tenant *uuid.UUID, key string) db.WorkflowJob {
		params := db.EnqueueWorkflowJobParams{JobType: "domain_dns_verify", DedupeKey: &key}
		if tenant != nil {
			params.TenantID = &*tenant
		}
		job, err := q.EnqueueWorkflowJob(ctx, params)
		require.NoError(t, err)
		return job
	}
	mine := enqueue(&active, "domain:a")
	again := enqueue(&active, "domain:a")
	assert.Equal(t, mine.ID, again.ID, "a pending job with the same dedupe key is reused")
	platform := enqueue(nil, "platform")
	closingJob := enqueue(&closing, "domain:c")

	runnable, err := q.ListRunnableWorkflowJobs(ctx, db.ListRunnableWorkflowJobsParams{StaleLockedBefore: pgtype.Timestamptz{Time: time.Now().Add(-time.Minute), Valid: true}, Limit: 10})
	require.NoError(t, err)
	var ids []uuid.UUID
	for _, job := range runnable {
		ids = append(ids, job.ID)
	}
	assert.ElementsMatch(t, []uuid.UUID{mine.ID, platform.ID, closingJob.ID}, ids, "a closing workspace's jobs still run")

	started, err := q.StartWorkflowJob(ctx, db.StartWorkflowJobParams{ID: mine.ID, LockedBy: ptr("scheduler-1"), StaleLockedBefore: pgtype.Timestamptz{Time: time.Now().Add(-time.Minute), Valid: true}})
	require.NoError(t, err)
	assert.Equal(t, int32(1), started.AttemptCount)
	failed, err := q.FailWorkflowJob(ctx, db.FailWorkflowJobParams{ID: mine.ID, AttemptCount: 1, AvailableAt: time.Now().Add(time.Minute), LastError: ptr("dns timeout")})
	require.NoError(t, err)
	assert.Equal(t, "failed", failed.Status)
	_, err = q.CompleteWorkflowJob(ctx, db.CompleteWorkflowJobParams{ID: mine.ID, AttemptCount: 2})
	require.Error(t, err, "a stale attempt cannot complete the job")

	entry, err := q.CreateAuditLog(ctx, db.CreateAuditLogParams{
		TenantID: &active, ActorID: "scheduler", ActorKind: "system",
		Action: "domain.verify", ResourceType: "domain", Status: "success", Details: []byte(`{}`),
	})
	require.NoError(t, err)
	assert.Equal(t, "scheduler", entry.ActorID)
}

// TestIntegrationAbandonedFinalAttemptsFail checks that a job whose final attempt lost its worker
// stops counting as outstanding once its lease expires, and that a held lease is left alone.
func TestIntegrationAbandonedFinalAttemptsFail(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	insert := func(key string, lockedAt time.Time, attempts int) {
		_, err := pool.Exec(ctx, `INSERT INTO workflow_jobs (job_type, status, dedupe_key, attempt_count, max_attempts, locked_at, locked_by)
			VALUES ('domain_dns_provision', 'running', $1, $2, 3, $3, 'scheduler-1')`, key, attempts, lockedAt)
		require.NoError(t, err)
	}
	staleBefore := time.Now().Add(-15 * time.Minute)
	insert("domain:abandoned", staleBefore.Add(-time.Minute), 3)
	insert("domain:held", time.Now(), 3)
	insert("domain:reclaimable", staleBefore.Add(-time.Minute), 1)
	outstanding := func(key string) bool {
		t.Helper()
		found, err := q.WorkflowJobOutstanding(ctx, db.WorkflowJobOutstandingParams{JobType: "domain_dns_provision", DedupeKey: &key})
		require.NoError(t, err)
		return found
	}
	require.True(t, outstanding("domain:abandoned"), "an abandoned final attempt blocks until it is failed")

	failed, err := q.FailAbandonedWorkflowJobs(ctx, pgtype.Timestamptz{Time: staleBefore, Valid: true})
	require.NoError(t, err)
	assert.Equal(t, int64(1), failed)
	assert.False(t, outstanding("domain:abandoned"))
	assert.True(t, outstanding("domain:held"), "a lease still held is left to its worker")
	assert.True(t, outstanding("domain:reclaimable"), "a job with attempts left is reclaimed, not failed")
}

func TestIntegrationListActiveWorkspaceOwnerEmails(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	var tenant, other uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO tenants (slug) VALUES ('owned') RETURNING id`).Scan(&tenant))
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO tenants (slug) VALUES ('other') RETURNING id`).Scan(&other))
	member := func(workspace uuid.UUID, email *string, status, role string) uuid.UUID {
		var id uuid.UUID
		require.NoError(t, pool.QueryRow(ctx, `INSERT INTO users (email, status) VALUES ($1, $2) RETURNING id`, email, status).Scan(&id))
		_, err := pool.Exec(ctx, `INSERT INTO workspace_members (tenant_id, user_id, role) VALUES ($1, $2, $3)`, workspace, id, role)
		require.NoError(t, err)
		return id
	}
	first := member(tenant, ptr("first@example.test"), "active", "owner")
	second := member(tenant, ptr("second@example.test"), "active", "owner")
	member(tenant, ptr("admin@example.test"), "active", "admin")
	member(tenant, ptr("disabled@example.test"), "disabled", "owner")
	member(tenant, nil, "active", "owner")
	member(tenant, ptr("  "), "active", "owner")
	member(other, ptr("elsewhere@example.test"), "active", "owner")

	got, err := q.ListActiveWorkspaceOwnerEmails(ctx, tenant)
	require.NoError(t, err)
	assert.Equal(t, []db.ListActiveWorkspaceOwnerEmailsRow{
		{UserID: first, Email: "first@example.test"},
		{UserID: second, Email: "second@example.test"},
	}, got, "every active owner with an address, of this workspace only")
}

func ptr(value string) *string { return &value }
