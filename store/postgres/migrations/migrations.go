// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package migrations owns core's Postgres schema: the embedded goose migrations, starting from the
// 00001_core.sql baseline.
//
// corbie migrate applies them before any service starts. A migration that has been applied is never
// rewritten; a schema change is a new file after the latest one. Cloud has its own migration set
// with its own version table, applied after core's (core/ARCHITECTURE.md, "Data").
package migrations

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// FS holds the versioned migrations.
//
//go:embed *.sql
var FS embed.FS

// VersionTable is the goose version table for core's migrations.
const VersionTable = "goose_db_version"

// NewProvider returns a goose provider over FS. Every caller, including tests and corbie migrate,
// uses it so that the table name and options never drift between them.
func NewProvider(db *sql.DB, options ...goose.ProviderOption) (*goose.Provider, error) {
	options = append(options, goose.WithTableName(VersionTable))
	provider, err := goose.NewProvider(goose.DialectPostgres, db, FS, options...)
	if err != nil {
		return nil, fmt.Errorf("create migration provider: %w", err)
	}
	return provider, nil
}

// Up applies every pending migration under goose's Postgres advisory lock, so concurrent runs
// apply each migration once.
func Up(ctx context.Context, db *sql.DB) error {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return fmt.Errorf("create migration lock: %w", err)
	}
	provider, err := NewProvider(db, goose.WithSessionLocker(locker))
	if err != nil {
		return err
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

// ErrPending reports a database that lacks a migration this binary embeds.
var ErrPending = errors.New("postgres schema has pending migrations; run corbie migrate")

// Verify returns ErrPending unless every migration in FS has been applied. A service calls it at
// startup and refuses to start on an error: only corbie migrate changes the schema. A database
// ahead of the binary passes, so a rolling deployment can migrate before replacing old processes.
func Verify(ctx context.Context, db *sql.DB) error {
	provider, err := NewProvider(db)
	if err != nil {
		return err
	}
	pending, err := provider.HasPending(ctx)
	if err != nil {
		return fmt.Errorf("check migrations: %w", err)
	}
	if pending {
		return ErrPending
	}
	return nil
}
