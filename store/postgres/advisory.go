// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3/lock"
)

// NewAdvisoryLocker returns a goose locker that serializes a migrator's runs
// across processes with a Postgres advisory lock.
//
// It exists for migrations whose schema lives outside Postgres: the migrated
// database is not the one goose passes to the locker, so Lock takes a
// connection from pool and keeps it for the duration of the migration, as a
// session-level advisory lock belongs to its connection. key names the lock, so
// two migrators share it only when they pass the same key.
//
// A Lock while the same locker already holds the lock is an error rather than a
// deadlock: goose calls Lock and Unlock in pairs.
func NewAdvisoryLocker(pool *pgxpool.Pool, key string) lock.Locker {
	return &advisoryLocker{pool: pool, key: key}
}

// advisoryLocker holds one advisory lock at a time; mu guards conn, the
// connection holding it.
type advisoryLocker struct {
	pool *pgxpool.Pool
	key  string

	mu   sync.Mutex
	conn *pgxpool.Conn
}

// Lock blocks until the advisory lock is held.
func (l *advisoryLocker) Lock(ctx context.Context, _ *sql.DB) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.validate(); err != nil {
		return err
	}
	if l.conn != nil {
		return fmt.Errorf("postgres advisory lock %q is already held", l.key)
	}
	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire postgres connection for advisory lock %q: %w", l.key, err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended($1, 0))", l.key); err != nil {
		conn.Release()
		return fmt.Errorf("take postgres advisory lock %q: %w", l.key, err)
	}
	l.conn = conn
	return nil
}

// Unlock releases the advisory lock and its connection. goose passes a context
// detached from the migration, so a cancelled migration still releases it.
func (l *advisoryLocker) Unlock(ctx context.Context, _ *sql.DB) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil {
		return fmt.Errorf("postgres advisory lock %q is not held", l.key)
	}
	conn := l.conn
	l.conn = nil
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_unlock(hashtextextended($1, 0))", l.key); err != nil {
		// The session may still hold the lock: close the connection, which ends the session and
		// its locks, instead of returning it to the pool for the next migrator to block on.
		_ = conn.Hijack().Close(ctx)
		return fmt.Errorf("release postgres advisory lock %q: %w", l.key, err)
	}
	conn.Release()
	return nil
}

// validate rejects the dependencies a caller cannot fail through the
// constructor, which returns a locker and not an error.
func (l *advisoryLocker) validate() error {
	if l.pool == nil {
		return fmt.Errorf("postgres advisory lock %q has no pool", l.key)
	}
	if strings.TrimSpace(l.key) == "" {
		return fmt.Errorf("postgres advisory lock key is empty")
	}
	return nil
}
