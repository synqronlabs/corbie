// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"uuid"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

const (
	// listenerLimit is the contract's listener_breakdown item limit.
	listenerLimit = 10
	// queryTimeout is the default ceiling on one analytics operation's ledger queries.
	queryTimeout = 5 * time.Second
	// lifecycleTimeout is the longer ceiling the high-cost cohort queries get.
	lifecycleTimeout = 10 * time.Second
	// querySlots is the default number of ledger queries one control plane runs at once.
	querySlots = 2
)

// Queryer is what the analytics operations read: tenant-scoped aggregates over the mail ledger.
// *Store implements it.
type Queryer interface {
	TimeSeries(ctx context.Context, tenantID uuid.UUID, window Window, granularity Granularity) ([]TimeBucket, error)
	ListenerOverview(ctx context.Context, tenantID, listenerID uuid.UUID, window Window, granularity Granularity) ([]TimeBucket, error)
	ListenerBreakdown(ctx context.Context, tenantID uuid.UUID, window Window, limit int) (ListenerRanking, error)
	Breakdown(ctx context.Context, tenantID uuid.UUID, query MetricQuery) (BreakdownResult, error)
	Series(ctx context.Context, tenantID uuid.UUID, query MetricQuery) ([]SeriesValue, error)
	Lifecycle(ctx context.Context, tenantID uuid.UUID, window Window, observationEnd time.Time, granularity Granularity) (LifecycleResult, error)
	DomainLifecycle(ctx context.Context, tenantID uuid.UUID, query DomainQuery) (DomainLifecycleResult, error)
	ActivityHeatmap(ctx context.Context, tenantID uuid.UUID, window Window) ([]HeatmapCell, error)
	TaskSizeStatistics(ctx context.Context, tenantID uuid.UUID, window Window, granularity Granularity) ([]TaskSizeBucket, error)
}

// ListenerReader reads one workspace's listener. *db.Queries implements it.
type ListenerReader interface {
	GetListenerByTenant(ctx context.Context, arg db.GetListenerByTenantParams) (db.Listener, error)
}

// Options are what a Service is built from. Listeners and Logger are required; Analytics is
// optional so a control plane deployed without ClickHouse keeps serving the rest of its API, with
// the analytics operations answering 503 mail_analytics_unavailable.
type Options struct {
	Analytics Queryer
	Listeners ListenerReader
	Logger    *slog.Logger
	// Slots is how many analytics queries may run at once; zero or less uses the default.
	Slots int
	// QueryTimeout bounds one operation's ordinary ledger queries; zero or less uses the default.
	QueryTimeout time.Duration
	// LifecycleTimeout bounds the cohort queries; zero or less uses the default.
	LifecycleTimeout time.Duration
	// Now is the clock queried_at is read from; nil uses time.Now.
	Now func() time.Time
}

// Service holds the analytics operations: interval and allow-list validation, bucket completion,
// query concurrency, and listener identity. It never sees HTTP types.
type Service struct {
	analytics        Queryer
	listeners        ListenerReader
	logger           *slog.Logger
	slots            chan struct{}
	queryTimeout     time.Duration
	lifecycleTimeout time.Duration
	now              func() time.Time
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Listeners == nil || opts.Logger == nil {
		return nil, errors.New("analytics: listeners and logger are required")
	}
	slots := opts.Slots
	if slots <= 0 {
		slots = querySlots
	}
	ordinary := opts.QueryTimeout
	if ordinary <= 0 {
		ordinary = queryTimeout
	}
	cohort := opts.LifecycleTimeout
	if cohort <= 0 {
		cohort = lifecycleTimeout
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Service{
		analytics: opts.Analytics, listeners: opts.Listeners, logger: opts.Logger,
		slots: make(chan struct{}, slots), queryTimeout: ordinary, lifecycleTimeout: cohort, now: now,
	}, nil
}

// acquire takes one query slot without waiting. A full slots set is answered 429, and a control
// plane without a ledger store 503.
func (s *Service) acquire() (func(), error) {
	if s.analytics == nil {
		return nil, ErrUnavailable
	}
	select {
	case s.slots <- struct{}{}:
		return func() { <-s.slots }, nil
	default:
		return nil, ErrBusy
	}
}

// queryFailed records a ledger query's cause and returns the contract's 503 problem.
func (s *Service) queryFailed(ctx context.Context, what string, tenantID uuid.UUID, err error) error {
	s.log(ctx).ErrorContext(ctx, what+" failed", "tenant_id", tenantID, "err", err)
	return fmt.Errorf("%w: %w", ErrQueryFailed, err)
}

// listenerLookupFailed records a listener name that could not be read and returns the contract's
// 500 problem.
func (s *Service) listenerLookupFailed(ctx context.Context, tenantID uuid.UUID, err error) error {
	s.log(ctx).ErrorContext(ctx, "name a mail analytics listener failed", "tenant_id", tenantID, "err", err)
	return fmt.Errorf("%w: %w", ErrRepresentation, err)
}

// log is the service's logger with the request's trace.
func (s *Service) log(ctx context.Context) *slog.Logger {
	return telemetry.LoggerWithTrace(s.logger, ctx)
}
