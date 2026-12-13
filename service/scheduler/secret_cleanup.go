// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// secretCleanupInterval is how often the sweep claims queued Vault deletions. The queue is a
// retry-safe list, so a frequent tick only shortens how long a rotated credential lingers.
const secretCleanupInterval = 30 * time.Second

// secretCleanupBatch is how many deletions one sweep claims before yielding.
const secretCleanupBatch = 32

// secretCleanupStore is the queue the resource services write when a relay, storage integration, or
// webhook drops or rotates its Vault entry.
type secretCleanupStore interface {
	ClaimNextSecretCleanup(ctx context.Context) (db.SecretCleanupJob, error)
	CompleteSecretCleanup(ctx context.Context, vaultPath string) error
	RetrySecretCleanup(ctx context.Context, arg db.RetrySecretCleanupParams) error
}

// secretDeleter removes a Vault path and everything under it. *secrets.VaultTenantResourceSecretStore
// implements it; a missing path is not an error, so a retried deletion succeeds.
type secretDeleter interface {
	DeletePath(ctx context.Context, secretRef string) error
}

// secretCleanupDriver drains the secret cleanup queue. It is a scan rather than a workflow job:
// the queue already holds the work and its retry schedule.
type secretCleanupDriver struct {
	logger  *slog.Logger
	queries secretCleanupStore
	secrets secretDeleter
}

func newSecretCleanupDriver(logger *slog.Logger, queries secretCleanupStore, secrets secretDeleter) *secretCleanupDriver {
	return &secretCleanupDriver{logger: logger, queries: queries, secrets: secrets}
}

func (d *secretCleanupDriver) Name() string                { return "secret-cleanup" }
func (d *secretCleanupDriver) JobTypes() []string          { return nil }
func (d *secretCleanupDriver) ScanInterval() time.Duration { return secretCleanupInterval }
func (d *secretCleanupDriver) SubscriptionSubjects() []string {
	return nil
}
func (d *secretCleanupDriver) RegisterSubscriptions(context.Context, *Service) ([]jetstream.ConsumeContext, error) {
	return nil, nil
}
func (d *secretCleanupDriver) ProcessJob(context.Context, db.WorkflowJob) error { return nil }

// Scan claims and deletes queued paths until the queue's due work is empty or the batch is spent.
// A failed delete is rescheduled with its error recorded; the next claim retries it.
func (d *secretCleanupDriver) Scan(ctx context.Context, _ func(context.Context, WorkflowEnqueueRequest) error) error {
	logger := telemetry.LoggerWithTrace(d.logger, ctx)
	deleted := 0
	for range secretCleanupBatch {
		job, err := d.queries.ClaimNextSecretCleanup(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return err
		}
		if err := d.secrets.DeletePath(ctx, job.VaultPath); err != nil {
			message := err.Error()
			if retryErr := d.queries.RetrySecretCleanup(ctx, db.RetrySecretCleanupParams{
				VaultPath: job.VaultPath, LastError: &message,
			}); retryErr != nil {
				logger.ErrorContext(ctx, "reschedule secret cleanup failed", "vault_path", job.VaultPath, "err", retryErr)
			}
			logger.WarnContext(ctx, "delete secret failed", "vault_path", job.VaultPath, "err", err)
			continue
		}
		if err := d.queries.CompleteSecretCleanup(ctx, job.VaultPath); err != nil {
			return err
		}
		deleted++
	}
	if deleted > 0 {
		logger.InfoContext(ctx, "deleted queued secrets", "count", deleted)
	}
	return nil
}
