// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeRetentionStore struct {
	sessions, invites, tokens, apps time.Time
	deviceCalls                     int
}

func (s *fakeRetentionStore) DeleteExpiredAuthSessions(_ context.Context, cutoff time.Time) (int64, error) {
	s.sessions = cutoff
	return 1, nil
}

func (s *fakeRetentionStore) DeleteFinishedWorkspaceInvites(_ context.Context, cutoff time.Time) (int64, error) {
	s.invites = cutoff
	return 2, nil
}

func (s *fakeRetentionStore) DeleteFinishedAPITokens(_ context.Context, cutoff pgtype.Timestamptz) (int64, error) {
	s.tokens = cutoff.Time
	return 3, nil
}

func (s *fakeRetentionStore) DeleteExpiredDeviceAuthorizations(context.Context) (int64, error) {
	s.deviceCalls++
	return 4, nil
}

func (s *fakeRetentionStore) DeleteFinishedAppTokens(_ context.Context, cutoff time.Time) (int64, error) {
	s.apps = cutoff
	return 5, nil
}

func TestRetentionSweepUsesEachWindow(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store := &fakeRetentionStore{}
	driver := newRetentionDriver(slog.New(slog.DiscardHandler), store, nil)
	driver.now = func() time.Time { return now }

	require.NoError(t, driver.Scan(context.Background(), nil))

	assert.Equal(t, now.Add(-sessionRetention), store.sessions)
	assert.Equal(t, now.Add(-inviteRetention), store.invites)
	assert.Equal(t, now.Add(-apiTokenRetention), store.tokens)
	assert.Equal(t, now.Add(-appTokenRetention), store.apps)
	assert.Equal(t, 1, store.deviceCalls, "expired device flows are purged by their own day-old query")
}
