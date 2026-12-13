// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	db "corbie.sh/store/postgres/gen"
)

// TxRunner runs a resource's writes in one transaction: all of them commit, or none.
type TxRunner interface {
	RunInTx(ctx context.Context, fn func(db.Querier) error) error
}

// TxBeginner starts a transaction; *pgxpool.Pool implements it.
type TxBeginner interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

type txRunner struct {
	beginner TxBeginner
}

// NewTxRunner runs transactions on beginner.
func NewTxRunner(beginner TxBeginner) (TxRunner, error) {
	if beginner == nil {
		return nil, errors.New("api: a transaction runner needs a beginner")
	}
	return txRunner{beginner: beginner}, nil
}

// RunInTx calls fn with queries in a new transaction, commits when fn succeeds, and rolls back
// when it fails, returning fn's error.
func (r txRunner) RunInTx(ctx context.Context, fn func(db.Querier) error) error {
	tx, err := r.beginner.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	if err := fn(db.New(tx)); err != nil {
		if rollbackErr := tx.Rollback(ctx); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			return fmt.Errorf("rollback transaction after %w: %w", err, rollbackErr)
		}
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}
