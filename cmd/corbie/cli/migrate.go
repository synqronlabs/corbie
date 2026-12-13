// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"corbie.sh/config"
	chmigrations "corbie.sh/store/clickhouse/migrations"
	"corbie.sh/store/postgres"
	pgmigrations "corbie.sh/store/postgres/migrations"
)

// migrateService names the command when it reads its secrets.
const migrateService = "migrate"

// clickHouseLockPrefix scopes the Postgres advisory lock that serializes ClickHouse migrations to
// one ClickHouse database.
const clickHouseLockPrefix = "corbie/clickhouse-migrations/"

func migrateCommand() Command {
	return Command{
		Name:    "migrate",
		Summary: "apply the Postgres and ClickHouse schema migrations",
		Run:     runMigrate,
	}
}

// runMigrate applies core's Postgres migrations, then the ClickHouse ledger migrations. It is the
// only process that changes either schema; services check the version they need and refuse to
// start without it. Concurrent runs are safe: goose's session lock serializes the Postgres
// migrations, and a Postgres advisory lock serializes the ClickHouse ones.
func runMigrate(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	skipClickHouse := fs.Bool("skip-clickhouse", false, "apply only the Postgres migrations")
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: migrate takes no arguments", ErrUsage)
	}

	cfg, provider, err := loadMigrateConfig(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = config.CloseSecretProvider(provider) }()

	pool, err := openMigratePool(ctx, provider, cfg.DB)
	if err != nil {
		return err
	}
	defer pool.Close()

	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()
	if err := pgmigrations.Up(ctx, db); err != nil {
		return fmt.Errorf("postgres: %w", err)
	}
	env.printf("postgres: migrations applied\n")

	if *skipClickHouse {
		return nil
	}
	if err := migrateClickHouse(ctx, provider, pool, cfg.ClickHouse); err != nil {
		return fmt.Errorf("clickhouse: %w", err)
	}
	env.printf("clickhouse: migrations applied\n")
	return nil
}

func loadMigrateConfig(ctx context.Context) (*config.App, config.SecretProvider, error) {
	boot, err := config.LoadBootstrap()
	if err != nil {
		return nil, nil, err
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	provider, err := config.NewRuntimeSecretProvider(ctx, boot)
	if err != nil {
		return nil, nil, fmt.Errorf("open secret provider: %w", err)
	}
	return cfg, provider, nil
}

func openMigratePool(ctx context.Context, provider config.SecretProvider, cfg config.Database) (*pgxpool.Pool, error) {
	cfg, err := config.ResolveDatabaseSecrets(ctx, provider, migrateService, cfg)
	if err != nil {
		return nil, err
	}
	pool, err := postgres.New(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to postgres: %w", err)
	}
	return pool, nil
}

func migrateClickHouse(ctx context.Context, provider config.SecretProvider, pool *pgxpool.Pool, cfg config.ClickHouse) error {
	cfg, err := config.ResolveClickHouseSecrets(ctx, provider, migrateService, cfg)
	if err != nil {
		return err
	}
	if cfg, err = config.ResolveClickHouse(cfg); err != nil {
		return err
	}
	if cfg.DSN == "" {
		return errors.New("clickhouse.dsn_ref resolved to an empty DSN")
	}
	locker := postgres.NewAdvisoryLocker(pool, clickHouseLockPrefix+cfg.Database)
	return chmigrations.Up(ctx, cfg.DSN, cfg, locker)
}

// printf writes progress to Stdout. A failed write is dropped: the exit code reports the outcome.
func (e Env) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(e.Stdout, format, args...)
}
