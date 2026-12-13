// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package migrations

import (
	"context"
	"fmt"

	"github.com/pressly/goose/v3/database"
)

// newVersionTableStore returns goose's ClickHouse store, with the version table
// created on the Replicated engine so that every replica shares one migration
// history.
func newVersionTableStore() (*versionTableStore, error) {
	store, err := database.NewStore(database.DialectClickHouse, versionTable)
	if err != nil {
		return nil, fmt.Errorf("create clickhouse migration store: %w", err)
	}
	return &versionTableStore{Store: store}, nil
}

// versionTableStore overrides only the creation of the version table; goose
// reads and writes the history with the embedded store's ClickHouse queries.
type versionTableStore struct {
	database.Store
}

// CreateVersionTable creates the version table on the Replicated engine, which
// goose's own ClickHouse store creates on the local-only MergeTree engine.
func (s *versionTableStore) CreateVersionTable(ctx context.Context, db database.DBTxConn) error {
	stmt := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s
(
    version_id Int64,
    is_applied UInt8,
    date Date DEFAULT now(),
    tstamp DateTime DEFAULT now()
)
ENGINE = ReplicatedMergeTree
ORDER BY (date, tstamp, version_id)`, quoteIdent(versionTable))
	if _, err := db.ExecContext(ctx, stmt); err != nil {
		return fmt.Errorf("ensure replicated clickhouse migration history: %w", err)
	}
	return nil
}
