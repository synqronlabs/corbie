// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	db "corbie.sh/store/postgres/gen"
)

// QueryTxRunner runs work inside one database transaction.
type QueryTxRunner interface {
	// RunInTx runs fn inside one transaction and commits it when fn returns nil.
	RunInTx(ctx context.Context, fn func(db.Querier) error) error
}

// NewQueryTxRunner builds a transaction runner over a connection pool.
func NewQueryTxRunner(pool *pgxpool.Pool) QueryTxRunner {
	return poolQueryTxRunner{pool: pool}
}

type poolQueryTxRunner struct {
	pool *pgxpool.Pool
}

// RunInTx implements QueryTxRunner.
func (r poolQueryTxRunner) RunInTx(ctx context.Context, fn func(db.Querier) error) error {
	if fn == nil {
		return nil
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	if err := fn(db.New(tx)); err != nil {
		if rollbackErr := tx.Rollback(ctx); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			return errors.Join(err, fmt.Errorf("rollback transaction: %w", rollbackErr))
		}
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}
