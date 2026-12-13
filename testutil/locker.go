// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package testutil

import (
	"context"
	"database/sql"
)

// Locker is an in-process goose lock.Locker: one token in a channel serializes
// migration runs without a lock service. It is for tests only.
type Locker struct {
	tokens chan struct{}
}

// NewLocker returns a Locker that is free.
func NewLocker() *Locker {
	locker := &Locker{tokens: make(chan struct{}, 1)}
	locker.tokens <- struct{}{}
	return locker
}

// Lock takes the token, waiting until it is free or the context ends.
func (l *Locker) Lock(ctx context.Context, _ *sql.DB) error {
	select {
	case <-l.tokens:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Unlock returns the token.
func (l *Locker) Unlock(context.Context, *sql.DB) error {
	l.tokens <- struct{}{}
	return nil
}
