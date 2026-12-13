// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"

	db "corbie.sh/store/postgres/gen"
)

// How long each identity row is kept after it stops being usable, decided with
// the operator on 2026-11-30. Expired device flows are purged after a day by
// their own query. System mail jobs are kept indefinitely: their
// unique (kind, dedupe_key) is what suppresses a repeat notice.
const (
	sessionRetention  = 30 * 24 * time.Hour
	inviteRetention   = 30 * 24 * time.Hour
	apiTokenRetention = 30 * 24 * time.Hour
	appTokenRetention = 30 * 24 * time.Hour
	retentionInterval = 24 * time.Hour
)

type retentionStore interface {
	DeleteExpiredAuthSessions(ctx context.Context, cutoff time.Time) (int64, error)
	DeleteFinishedWorkspaceInvites(ctx context.Context, cutoff time.Time) (int64, error)
	DeleteFinishedAPITokens(ctx context.Context, cutoff pgtype.Timestamptz) (int64, error)
	DeleteExpiredDeviceAuthorizations(ctx context.Context) (int64, error)
	DeleteFinishedAppTokens(ctx context.Context, cutoff time.Time) (int64, error)
}

// retentionDriver deletes identity rows whose retention window has passed. The
// sweep is a scan, not a queued job: a deployment that restarts often still
// converges, and a missed day costs nothing.
type retentionDriver struct {
	logger  *slog.Logger
	queries retentionStore
	tx      QueryTxRunner
	now     func() time.Time
}

func newRetentionDriver(logger *slog.Logger, queries retentionStore, tx QueryTxRunner) *retentionDriver {
	return &retentionDriver{logger: logger, queries: queries, tx: tx, now: time.Now}
}

func (d *retentionDriver) Name() string                   { return "identity-retention" }
func (d *retentionDriver) JobTypes() []string             { return nil }
func (d *retentionDriver) ScanInterval() time.Duration    { return retentionInterval }
func (d *retentionDriver) SubscriptionSubjects() []string { return nil }
func (d *retentionDriver) RegisterSubscriptions(context.Context, *Service) ([]jetstream.ConsumeContext, error) {
	return nil, nil
}
func (d *retentionDriver) ProcessJob(context.Context, db.WorkflowJob) error { return nil }

// Scan removes each kind of finished row whose retention window has passed.
func (d *retentionDriver) Scan(ctx context.Context, _ func(context.Context, WorkflowEnqueueRequest) error) error {
	now := d.now().UTC()
	cutoffs := retentionCutoffs{
		sessions: now.Add(-sessionRetention),
		invites:  now.Add(-inviteRetention),
		tokens:   now.Add(-apiTokenRetention),
		apps:     now.Add(-appTokenRetention),
	}
	if d.tx != nil {
		return d.tx.RunInTx(ctx, func(q db.Querier) error { return d.sweep(ctx, q, cutoffs) })
	}
	return d.sweep(ctx, d.queries, cutoffs)
}

type retentionCutoffs struct {
	sessions, invites, tokens, apps time.Time
}

func (d *retentionDriver) sweep(ctx context.Context, q retentionStore, cutoffs retentionCutoffs) error {
	counts := make(map[string]int64, 5)
	cutoff := func(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
	for _, step := range []struct {
		name string
		run  func() (int64, error)
	}{
		{"sessions", func() (int64, error) { return q.DeleteExpiredAuthSessions(ctx, cutoffs.sessions) }},
		{"invites", func() (int64, error) { return q.DeleteFinishedWorkspaceInvites(ctx, cutoffs.invites) }},
		{"api_tokens", func() (int64, error) { return q.DeleteFinishedAPITokens(ctx, cutoff(cutoffs.tokens)) }},
		{"device_authorizations", func() (int64, error) { return q.DeleteExpiredDeviceAuthorizations(ctx) }},
		{"app_tokens", func() (int64, error) { return q.DeleteFinishedAppTokens(ctx, cutoffs.apps) }},
	} {
		n, err := step.run()
		if err != nil {
			return fmt.Errorf("identity retention: delete %s: %w", step.name, err)
		}
		counts[step.name] = n
	}
	d.logger.InfoContext(ctx, "identity retention sweep", "deleted", counts)
	return nil
}
