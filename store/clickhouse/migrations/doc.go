// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package migrations owns the versioned ClickHouse schema of the mail ledger.
//
// corbie migrate is the only process that changes the ClickHouse schema: it
// applies the embedded goose migrations and exits. Services never apply
// ClickHouse DDL; before they start writing they check that the database has
// the version this build requires, with Verify.
//
// The database must exist already, on the Replicated engine, with ClickHouse
// Keeper behind it: the tables, the materialized views, and the version table
// are replicated, so every replica shares one schema and one history.
//
// Migrations run without SQL transactions, so they must stay retry-safe, which
// is why every statement is CREATE ... IF NOT EXISTS. An applied migration file
// is never rewritten; a schema change is a new file after the baseline.
//
// Up serializes concurrent runs through the goose lock.Locker its caller
// passes, which corbie migrate backs with a Postgres advisory lock.
package migrations
