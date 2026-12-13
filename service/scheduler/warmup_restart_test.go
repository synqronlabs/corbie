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

type fakeWarmupRestartStore struct{ idleBefore time.Time }

func (s *fakeWarmupRestartStore) RestartIdleIPAddressWarmup(_ context.Context, idleBefore pgtype.Timestamptz) (int64, error) {
	s.idleBefore = idleBefore.Time
	return 1, nil
}

func TestWarmupRestartTreatsThirtyDaysWithoutASendAsIdle(t *testing.T) {
	store := &fakeWarmupRestartStore{}
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	driver := newWarmupRestartDriver(slog.New(slog.DiscardHandler), store)
	driver.now = func() time.Time { return now }

	require.NoError(t, driver.Scan(t.Context(), nil))

	assert.Equal(t, now.Add(-30*24*time.Hour), store.idleBefore)
}
