// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

type fakeSecretCleanupStore struct {
	jobs     []db.SecretCleanupJob
	claimErr error
	retries  []db.RetrySecretCleanupParams
	done     []string
}

func (f *fakeSecretCleanupStore) ClaimNextSecretCleanup(context.Context) (db.SecretCleanupJob, error) {
	if f.claimErr != nil {
		return db.SecretCleanupJob{}, f.claimErr
	}
	if len(f.jobs) == 0 {
		return db.SecretCleanupJob{}, pgx.ErrNoRows
	}
	job := f.jobs[0]
	f.jobs = f.jobs[1:]
	return job, nil
}

func (f *fakeSecretCleanupStore) CompleteSecretCleanup(_ context.Context, path string) error {
	f.done = append(f.done, path)
	return nil
}

func (f *fakeSecretCleanupStore) RetrySecretCleanup(_ context.Context, arg db.RetrySecretCleanupParams) error {
	f.retries = append(f.retries, arg)
	return nil
}

type fakeSecretDeleter struct {
	fail map[string]error
}

func (f fakeSecretDeleter) DeletePath(_ context.Context, path string) error { return f.fail[path] }

func TestSecretCleanupDeletesQueuedPathsAndReschedulesFailures(t *testing.T) {
	store := &fakeSecretCleanupStore{jobs: []db.SecretCleanupJob{
		{VaultPath: "tenants/a/relays/one"},
		{VaultPath: "tenants/a/webhooks/two"},
	}}
	deleter := fakeSecretDeleter{fail: map[string]error{"tenants/a/webhooks/two": errors.New("vault unavailable")}}
	driver := newSecretCleanupDriver(slog.New(slog.DiscardHandler), store, deleter)

	require.NoError(t, driver.Scan(context.Background(), nil))
	assert.Equal(t, []string{"tenants/a/relays/one"}, store.done)
	require.Len(t, store.retries, 1)
	assert.Equal(t, "tenants/a/webhooks/two", store.retries[0].VaultPath)
	require.NotNil(t, store.retries[0].LastError)
	assert.Contains(t, *store.retries[0].LastError, "vault unavailable")
}

func TestSecretCleanupStopsAtAnEmptyQueue(t *testing.T) {
	store := &fakeSecretCleanupStore{}
	driver := newSecretCleanupDriver(slog.New(slog.DiscardHandler), store, fakeSecretDeleter{})
	require.NoError(t, driver.Scan(context.Background(), nil))
	assert.Empty(t, store.done)
}
