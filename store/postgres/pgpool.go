// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package postgres opens Postgres connection pools with the limits configured
// for a service.
package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"

	"corbie.sh/config"
)

// maxPoolConnections is pgxpool's upper bound for MaxConns and MinConns.
const maxPoolConnections = int64(1)<<31 - 1

// Config parses the configured DSN and applies the resolved pool sizing.
//
// The explicit service settings take precedence over any pool_* parameters in
// the DSN. db.max_idle_conns maps to pgxpool's MinConns, which keeps that many
// connections warm even while idle.
func Config(cfg config.Database) (*pgxpool.Config, error) {
	if cfg.MaxOpenConns <= 0 || int64(cfg.MaxOpenConns) > maxPoolConnections {
		return nil, fmt.Errorf("db.max_open_conns must be between 1 and %d, got %d", maxPoolConnections, cfg.MaxOpenConns)
	}
	if cfg.MaxIdleConns < 0 || cfg.MaxIdleConns > cfg.MaxOpenConns {
		return nil, fmt.Errorf("db.max_idle_conns must be between 0 and db.max_open_conns (%d), got %d", cfg.MaxOpenConns, cfg.MaxIdleConns)
	}

	poolConfig, err := pgxpool.ParseConfig(cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("parse postgres dsn: %w", err)
	}
	poolConfig.MaxConns = int32(cfg.MaxOpenConns)
	poolConfig.MinConns = int32(cfg.MaxIdleConns) // #nosec G115 -- pool sizing is validated config
	if cfg.ConnMaxLifetime > 0 {
		poolConfig.MaxConnLifetime = time.Duration(cfg.ConnMaxLifetime) * time.Second
	}
	return poolConfig, nil
}

// New opens a Postgres pool using Config.
func New(ctx context.Context, cfg config.Database) (*pgxpool.Pool, error) {
	poolConfig, err := Config(cfg)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("open postgres pool: %w", err)
	}
	if err := registerPoolMetrics(otel.Meter("corbie.sh/store/postgres"), poolStat(pool)); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres pool metrics: %w", err)
	}
	return pool, nil
}
