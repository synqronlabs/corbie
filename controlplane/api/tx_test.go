// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

// fakeTx records how a transaction ended. The embedded interface is nil: a call to any other method
// fails the test with a panic, which is how a runner that queried outside fn would show up.
type fakeTx struct {
	pgx.Tx
	committed, rolledBack  bool
	commitErr, rollbackErr error
}

func (t *fakeTx) Commit(context.Context) error {
	t.committed = true
	return t.commitErr
}

func (t *fakeTx) Rollback(context.Context) error {
	t.rolledBack = true
	return t.rollbackErr
}

type fakeBeginner struct {
	tx  *fakeTx
	err error
}

func (b fakeBeginner) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	if b.err != nil {
		return nil, b.err
	}
	return b.tx, nil
}

func TestRunInTxCommitsWhenFnSucceeds(t *testing.T) {
	tx := &fakeTx{}
	runner, err := NewTxRunner(fakeBeginner{tx: tx})
	require.NoError(t, err)

	called := false
	require.NoError(t, runner.RunInTx(context.Background(), func(q db.Querier) error {
		called = true
		assert.NotNil(t, q)
		return nil
	}))
	assert.True(t, called)
	assert.True(t, tx.committed)
	assert.False(t, tx.rolledBack)
}

func TestRunInTxRollsBackAndReturnsFnsError(t *testing.T) {
	tx := &fakeTx{rollbackErr: pgx.ErrTxClosed}
	runner, err := NewTxRunner(fakeBeginner{tx: tx})
	require.NoError(t, err)

	errFn := errors.New("domain already claimed")
	err = runner.RunInTx(context.Background(), func(db.Querier) error { return errFn })
	require.ErrorIs(t, err, errFn)
	assert.True(t, tx.rolledBack)
	assert.False(t, tx.committed)
}

func TestRunInTxReportsAFailedRollbackWithTheCause(t *testing.T) {
	errRollback := errors.New("connection lost")
	runner, err := NewTxRunner(fakeBeginner{tx: &fakeTx{rollbackErr: errRollback}})
	require.NoError(t, err)

	errFn := errors.New("domain already claimed")
	err = runner.RunInTx(context.Background(), func(db.Querier) error { return errFn })
	require.ErrorIs(t, err, errFn)
	require.ErrorIs(t, err, errRollback)
}

func TestRunInTxReportsBeginAndCommitFailures(t *testing.T) {
	errBegin := errors.New("pool closed")
	runner, err := NewTxRunner(fakeBeginner{err: errBegin})
	require.NoError(t, err)
	called := false
	err = runner.RunInTx(context.Background(), func(db.Querier) error { called = true; return nil })
	require.ErrorIs(t, err, errBegin)
	assert.False(t, called, "fn does not run without a transaction")

	errCommit := errors.New("serialization failure")
	runner, err = NewTxRunner(fakeBeginner{tx: &fakeTx{commitErr: errCommit}})
	require.NoError(t, err)
	require.ErrorIs(t, runner.RunInTx(context.Background(), func(db.Querier) error { return nil }), errCommit)
}

func TestNewTxRunnerNeedsABeginner(t *testing.T) {
	_, err := NewTxRunner(nil)
	require.Error(t, err)
}
