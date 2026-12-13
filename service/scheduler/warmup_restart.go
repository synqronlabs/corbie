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

// An IP in a pool with warmup steps that has neither started its warmup nor sent for
// warmupIdlePeriod starts its pool's ramp again from day 1 (core/docs/design/delivery.md, "Warmup
// and throttling").
const (
	warmupIdlePeriod      = 30 * 24 * time.Hour
	warmupRestartInterval = time.Hour
)

type warmupRestartStore interface {
	RestartIdleIPAddressWarmup(ctx context.Context, idleBefore pgtype.Timestamptz) (int64, error)
}

// warmupRestartDriver restarts idle IPs' warmup by moving their start to now. The edge agent derives
// each IP's cap from its start, so the change reaches the agent with its next configuration publish.
type warmupRestartDriver struct {
	logger  *slog.Logger
	queries warmupRestartStore
	now     func() time.Time
}

func newWarmupRestartDriver(logger *slog.Logger, queries warmupRestartStore) *warmupRestartDriver {
	return &warmupRestartDriver{logger: logger, queries: queries, now: time.Now}
}

func (d *warmupRestartDriver) Name() string                   { return "warmup-restart" }
func (d *warmupRestartDriver) JobTypes() []string             { return nil }
func (d *warmupRestartDriver) ScanInterval() time.Duration    { return warmupRestartInterval }
func (d *warmupRestartDriver) SubscriptionSubjects() []string { return nil }
func (d *warmupRestartDriver) RegisterSubscriptions(context.Context, *Service) ([]jetstream.ConsumeContext, error) {
	return nil, nil
}
func (d *warmupRestartDriver) ProcessJob(context.Context, db.WorkflowJob) error { return nil }

// Scan restarts the warmup of every IP idle for the whole period.
func (d *warmupRestartDriver) Scan(ctx context.Context, _ func(context.Context, WorkflowEnqueueRequest) error) error {
	idleBefore := pgtype.Timestamptz{Time: d.now().UTC().Add(-warmupIdlePeriod), Valid: true}
	restarted, err := d.queries.RestartIdleIPAddressWarmup(ctx, idleBefore)
	if err != nil {
		return fmt.Errorf("restart idle ip warmup: %w", err)
	}
	if restarted > 0 {
		d.logger.InfoContext(ctx, "restarted the warmup of idle ips", "count", restarted)
	}
	return nil
}
