// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// lockWait is how long a locker that should block is given to return before the
// test calls it blocked, and how long a released lock is given to be taken.
const lockWait = 500 * time.Millisecond

func TestIntegrationAdvisoryLockerSerializesTheSameKey(t *testing.T) {
	ctx := context.Background()
	pool := newIntegrationPool(t)
	const key = "corbie/clickhouse-migrations/test"

	first := NewAdvisoryLocker(pool, key)
	second := NewAdvisoryLocker(pool, key)
	require.NoError(t, first.Lock(ctx, nil))

	locked := make(chan error, 1)
	go func() { locked <- second.Lock(ctx, nil) }()

	select {
	case err := <-locked:
		require.Failf(t, "second locker returned while the first held the lock", "error: %v", err)
	case <-time.After(lockWait):
	}

	require.NoError(t, first.Unlock(ctx, nil))
	select {
	case err := <-locked:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		require.Fail(t, "second locker did not take the lock after the first released it")
	}
	require.NoError(t, second.Unlock(ctx, nil))
}

func TestIntegrationAdvisoryLockerDifferentKeysDoNotBlock(t *testing.T) {
	ctx := context.Background()
	pool := newIntegrationPool(t)

	first := NewAdvisoryLocker(pool, "corbie/clickhouse-migrations/one")
	second := NewAdvisoryLocker(pool, "corbie/clickhouse-migrations/two")
	require.NoError(t, first.Lock(ctx, nil))
	defer func() { require.NoError(t, first.Unlock(ctx, nil)) }()

	locked := make(chan error, 1)
	go func() { locked <- second.Lock(ctx, nil) }()
	select {
	case err := <-locked:
		require.NoError(t, err)
		require.NoError(t, second.Unlock(ctx, nil))
	case <-time.After(10 * time.Second):
		require.Fail(t, "a locker with a different key waited for the first")
	}
}

func TestIntegrationAdvisoryLockerRejectsSecondLock(t *testing.T) {
	ctx := context.Background()
	pool := newIntegrationPool(t)

	locker := NewAdvisoryLocker(pool, "corbie/clickhouse-migrations/test")
	require.NoError(t, locker.Lock(ctx, nil))
	defer func() { require.NoError(t, locker.Unlock(ctx, nil)) }()

	err := locker.Lock(ctx, nil)
	require.Error(t, err)
	assert.ErrorContains(t, err, "is already held")
}

// newIntegrationPool starts Postgres and returns a pool for it.
func newIntegrationPool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Image:        "postgres:18-alpine",
		ExposedPorts: []string{"5432/tcp"},
		Env: map[string]string{
			"POSTGRES_USER":     "dev",
			"POSTGRES_PASSWORD": "dev",
			"POSTGRES_DB":       "corbie",
		},
		WaitingFor: wait.ForLog("database system is ready to accept connections").
			WithStartupTimeout(60 * time.Second),
		Started: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ctr.Terminate(ctx)) })
	host, err := ctr.Host(ctx)
	require.NoError(t, err)
	port, err := ctr.MappedPort(ctx, "5432/tcp")
	require.NoError(t, err)
	dsn := fmt.Sprintf("postgres://dev:dev@%s:%s/corbie?sslmode=disable", host, port.Port())

	pool, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	require.Eventually(t, func() bool {
		return pool.Ping(ctx) == nil
	}, 30*time.Second, 500*time.Millisecond)
	return pool
}
