// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
)

// HoldBucket is the key-value bucket edge agents watch for held workspaces. *jetstream.KeyValue
// implements it.
type HoldBucket interface {
	Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error)
	Put(ctx context.Context, key string, value []byte) (uint64, error)
	Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error
	Keys(ctx context.Context, opts ...jetstream.WatchOpt) ([]string, error)
}

// holdReconcileInterval bounds how long a hold change that failed to publish
// stays invisible to the edge agents.
const holdReconcileInterval = 5 * time.Minute

// holdStore is the hold projection's read.
type holdStore interface {
	ListEffectiveTenantHolds(ctx context.Context) ([]db.ListEffectiveTenantHoldsRow, error)
}

// holdReconcileDriver republishes the held-workspace projection from Postgres
// whenever a live publish was missed and removes keys for workspaces that are
// no longer held. A hold change publishes after its commit; this scan makes the
// bucket converge even when that publish failed.
type holdReconcileDriver struct {
	logger  *slog.Logger
	queries holdStore
	bucket  HoldBucket
}

func newHoldReconcileDriver(logger *slog.Logger, queries holdStore, bucket HoldBucket) *holdReconcileDriver {
	return &holdReconcileDriver{logger: logger, queries: queries, bucket: bucket}
}

func (d *holdReconcileDriver) Name() string                   { return "tenant-holds" }
func (d *holdReconcileDriver) JobTypes() []string             { return nil }
func (d *holdReconcileDriver) ScanInterval() time.Duration    { return holdReconcileInterval }
func (d *holdReconcileDriver) SubscriptionSubjects() []string { return nil }
func (d *holdReconcileDriver) RegisterSubscriptions(context.Context, *Service) ([]jetstream.ConsumeContext, error) {
	return nil, nil
}
func (d *holdReconcileDriver) ProcessJob(context.Context, db.WorkflowJob) error { return nil }

// Scan republishes every held workspace and deletes stale keys.
func (d *holdReconcileDriver) Scan(ctx context.Context, _ func(context.Context, WorkflowEnqueueRequest) error) error {
	rows, err := d.queries.ListEffectiveTenantHolds(ctx)
	if err != nil {
		return fmt.Errorf("list held workspaces: %w", err)
	}
	held := make(map[uuid.UUID]struct{}, len(rows))
	for _, row := range rows {
		held[row.TenantID] = struct{}{}
		if err := d.publish(ctx, row); err != nil {
			return err
		}
	}
	return d.prune(ctx, held)
}

// publish writes the workspace's entry unless the bucket already holds the
// same bytes.
func (d *holdReconcileDriver) publish(ctx context.Context, row db.ListEffectiveTenantHoldsRow) error {
	value, err := proto.Marshal(&events.TenantHolds{
		Access: row.Access, Outbound: row.Outbound, UpdatedAtUnixMs: row.UpdatedAt.Time.UnixMilli(),
	})
	if err != nil {
		return fmt.Errorf("encode holds for %s: %w", row.TenantID, err)
	}
	key := bus.HoldKey(row.TenantID)
	existing, err := d.bucket.Get(ctx, key)
	switch {
	case err == nil:
		if bytes.Equal(existing.Value(), value) {
			return nil
		}
	case !errors.Is(err, jetstream.ErrKeyNotFound):
		return fmt.Errorf("read hold entry %s: %w", key, err)
	}
	if _, err := d.bucket.Put(ctx, key, value); err != nil {
		return fmt.Errorf("republish hold entry %s: %w", key, err)
	}
	d.logger.InfoContext(ctx, "republished workspace holds", "tenant_id", row.TenantID, "access", row.Access, "outbound", row.Outbound)
	return nil
}

// prune deletes entries for workspaces that are no longer held, including a
// key whose workspace was removed.
func (d *holdReconcileDriver) prune(ctx context.Context, held map[uuid.UUID]struct{}) error {
	keys, err := d.bucket.Keys(ctx)
	if errors.Is(err, jetstream.ErrNoKeysFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list hold entries: %w", err)
	}
	for _, key := range keys {
		if !strings.HasPrefix(key, "holds.") {
			continue
		}
		tenantID, err := uuid.Parse(strings.TrimPrefix(key, "holds."))
		if err != nil {
			continue
		}
		if _, ok := held[tenantID]; ok {
			continue
		}
		if err := d.bucket.Delete(ctx, key); err != nil {
			return fmt.Errorf("delete stale hold entry %s: %w", key, err)
		}
		d.logger.InfoContext(ctx, "removed stale workspace holds", "tenant_id", tenantID)
	}
	return nil
}
