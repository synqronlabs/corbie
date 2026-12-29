// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package tenant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// Store is what the workspace operations read. *db.Queries implements it.
type Store interface {
	Reader
	ListTenantsPage(ctx context.Context, arg db.ListTenantsPageParams) ([]db.ListTenantsPageRow, error)
	CreateTenant(ctx context.Context, slug string) (db.Tenant, error)
	GetTenantHolds(ctx context.Context, tenantID uuid.UUID) (db.GetTenantHoldsRow, error)
	ListTenantHolds(ctx context.Context, tenantID uuid.UUID) ([]db.TenantHold, error)
}

// HoldBucket is the key-value bucket edge agents watch for held workspaces (bus.EdgeHoldsBucket).
// jetstream.KeyValue implements it.
type HoldBucket interface {
	Put(ctx context.Context, key string, value []byte) (uint64, error)
	Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error
}

// Options are what a Service is built from. Lifecycle defaults to NopLifecycle and Clock to
// time.Now; the rest are required.
type Options struct {
	Store     Store
	Tx        api.TxRunner
	Bucket    HoldBucket
	Lifecycle Lifecycle
	Logger    *slog.Logger
	Clock     func() time.Time
}

// Service holds the workspace operations.
type Service struct {
	store     Store
	tx        api.TxRunner
	bucket    HoldBucket
	lifecycle Lifecycle
	logger    *slog.Logger
	now       func() time.Time
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil || opts.Bucket == nil || opts.Logger == nil {
		return nil, errors.New("tenant: store, transactions, hold bucket, and logger are required")
	}
	s := &Service{store: opts.Store, tx: opts.Tx, bucket: opts.Bucket, lifecycle: opts.Lifecycle, logger: opts.Logger, now: opts.Clock}
	if s.lifecycle == nil {
		s.lifecycle = NopLifecycle{}
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s, nil
}

// Held reports the scopes a workspace is held in.
func (s *Service) Held(ctx context.Context, tenantID uuid.UUID) (Held, error) {
	held, err := s.store.GetTenantHolds(ctx, tenantID)
	if err != nil {
		return Held{}, fmt.Errorf("tenant: read holds: %w", err)
	}
	return Held{Access: held.Access, Outbound: held.Outbound}, nil
}

// Get returns the workspace slug names and the scopes it is held in.
func (s *Service) Get(ctx context.Context, slug string) (Summary, error) {
	t, err := lookup(ctx, s.store, slug)
	if err != nil {
		return Summary{}, err
	}
	held, err := s.Held(ctx, t.ID)
	if err != nil {
		return Summary{}, err
	}
	return Summary{Tenant: t, Held: held}, nil
}

// List returns one page of workspaces, in slug order: page.Limit rows, for api.Paginate. The
// page's cursor is the last row's slug and ID.
func (s *Service) List(ctx context.Context, page api.Page) ([]Summary, error) {
	params := db.ListTenantsPageParams{RowLimit: page.Limit()}
	if page.HasCursor() {
		afterID, err := uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterSlug, params.AfterID = true, page.Cursor[0], afterID
	}
	rows, err := s.store.ListTenantsPage(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("tenant: list: %w", err)
	}
	out := make([]Summary, len(rows))
	for i, row := range rows {
		out[i] = Summary{Tenant: fromRow(row.Tenant), Held: Held{Access: row.AccessHeld, Outbound: row.OutboundHeld}}
	}
	return out, nil
}

// Create makes an active workspace with no members; its first owner is added separately.
func (s *Service) Create(ctx context.Context, slug string) (Tenant, error) {
	row, err := s.store.CreateTenant(ctx, slug)
	if api.IsUniqueViolation(err) {
		return Tenant{}, ErrSlugTaken
	}
	if err != nil {
		return Tenant{}, fmt.Errorf("tenant: create: %w", err)
	}
	return fromRow(row), nil
}

// Close closes an active workspace and releases its holds, recording each release by actor, then
// tells the edge agents and the Lifecycle. Closing a closed workspace returns it unchanged.
func (s *Service) Close(ctx context.Context, slug, actor string) (Tenant, error) {
	var closed Tenant
	var changed bool
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		row, err := q.CloseTenant(ctx, slug)
		if errors.Is(err, pgx.ErrNoRows) {
			closed, err = lookup(ctx, q, slug)
			return err
		}
		if err != nil {
			return fmt.Errorf("tenant: close: %w", err)
		}
		closed, changed = fromRow(row), true
		return releaseAll(ctx, q, row.ID, actor)
	})
	if err != nil || !changed {
		return closed, err
	}
	if err := s.publish(ctx, closed.ID); err != nil {
		telemetry.LoggerWithTrace(s.logger, ctx).ErrorContext(ctx, "publish the closed workspace's released holds", "tenant_id", closed.ID, "err", err)
	}
	if err := s.lifecycle.Closed(ctx, closed); err != nil {
		telemetry.LoggerWithTrace(s.logger, ctx).ErrorContext(ctx, "workspace lifecycle hook failed", "tenant_id", closed.ID, "event", "closed", "err", err)
	}
	return closed, nil
}

// releaseAll releases every hold on a closing workspace and records each release.
func releaseAll(ctx context.Context, q db.Querier, tenantID uuid.UUID, actor string) error {
	released, err := q.ReleaseTenantHolds(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("tenant: release holds: %w", err)
	}
	for _, hold := range released {
		if err := recordHold(ctx, q, hold, "released", actor); err != nil {
			return err
		}
	}
	return nil
}
