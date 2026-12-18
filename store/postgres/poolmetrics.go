// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// poolStats is the part of *pgxpool.Stat the pool metrics read, so tests can supply it.
type poolStats interface {
	AcquiredConns() int32
	IdleConns() int32
	ConstructingConns() int32
	MaxConns() int32
	EmptyAcquireCount() int64
	EmptyAcquireWaitTime() time.Duration
	CanceledAcquireCount() int64
}

// registerPoolMetrics observes the pool on every collection: connections by state against the
// maximum, and how often and how long callers waited because every connection was in use. A pool
// that is saturated shows here before it shows as slow requests.
//
// The registration is never unregistered: a service opens one pool and keeps it for its life.
func registerPoolMetrics(meter otelmetric.Meter, stat func() poolStats) error {
	connections, err := meter.Int64ObservableUpDownCounter("corbie.postgres.pool.connections",
		otelmetric.WithDescription("Pool connections by state: used, idle, or constructing."), otelmetric.WithUnit("{connection}"))
	if err != nil {
		return fmt.Errorf("create pool connections gauge: %w", err)
	}
	maxConns, err := meter.Int64ObservableUpDownCounter("corbie.postgres.pool.max_connections",
		otelmetric.WithDescription("Most connections the pool may open."), otelmetric.WithUnit("{connection}"))
	if err != nil {
		return fmt.Errorf("create pool max connections gauge: %w", err)
	}
	emptyAcquires, err := meter.Int64ObservableCounter("corbie.postgres.pool.empty_acquires",
		otelmetric.WithDescription("Acquires that waited because no connection was free."), otelmetric.WithUnit("{acquire}"))
	if err != nil {
		return fmt.Errorf("create pool empty acquires counter: %w", err)
	}
	emptyWait, err := meter.Float64ObservableCounter("corbie.postgres.pool.empty_acquire_wait",
		otelmetric.WithDescription("Total time acquires waited because no connection was free."), otelmetric.WithUnit("s"))
	if err != nil {
		return fmt.Errorf("create pool acquire wait counter: %w", err)
	}
	canceled, err := meter.Int64ObservableCounter("corbie.postgres.pool.canceled_acquires",
		otelmetric.WithDescription("Acquires canceled by their context before a connection was free."), otelmetric.WithUnit("{acquire}"))
	if err != nil {
		return fmt.Errorf("create pool canceled acquires counter: %w", err)
	}
	_, err = meter.RegisterCallback(func(_ context.Context, o otelmetric.Observer) error {
		s := stat()
		o.ObserveInt64(connections, int64(s.AcquiredConns()), otelmetric.WithAttributes(attribute.String("state", "used")))
		o.ObserveInt64(connections, int64(s.IdleConns()), otelmetric.WithAttributes(attribute.String("state", "idle")))
		o.ObserveInt64(connections, int64(s.ConstructingConns()), otelmetric.WithAttributes(attribute.String("state", "constructing")))
		o.ObserveInt64(maxConns, int64(s.MaxConns()))
		o.ObserveInt64(emptyAcquires, s.EmptyAcquireCount())
		o.ObserveFloat64(emptyWait, s.EmptyAcquireWaitTime().Seconds())
		o.ObserveInt64(canceled, s.CanceledAcquireCount())
		return nil
	}, connections, maxConns, emptyAcquires, emptyWait, canceled)
	if err != nil {
		return fmt.Errorf("register pool metrics: %w", err)
	}
	return nil
}

func poolStat(pool *pgxpool.Pool) func() poolStats {
	return func() poolStats { return pool.Stat() }
}
