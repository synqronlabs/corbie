// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package listener

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

// enabledStore pages through a fixed set of enabled listeners, in id order, as the query does.
type enabledStore struct {
	fakeStore
	rows  []db.ListNotificationListenersRow
	pages int
}

func (s *enabledStore) ListNotificationListeners(_ context.Context, arg db.ListNotificationListenersParams) ([]db.ListNotificationListenersRow, error) {
	s.pages++
	var page []db.ListNotificationListenersRow
	for _, row := range s.rows {
		if row.ID.String() > arg.AfterID.String() && len(page) < int(arg.Limit) {
			page = append(page, row)
		}
	}
	return page, nil
}

// recordingConsumers records each ensured listener and fails the ones in fail.
type recordingConsumers struct {
	ensured []uuid.UUID
	fail    map[uuid.UUID]bool
}

func (r *recordingConsumers) EnsureListenerConsumer(_ context.Context, _, listenerID uuid.UUID) error {
	if r.fail[listenerID] {
		return errors.New("tier unavailable")
	}
	r.ensured = append(r.ensured, listenerID)
	return nil
}

func (r *recordingConsumers) DeleteListenerConsumer(context.Context, uuid.UUID) error { return nil }

func enabledRows(n int) []db.ListNotificationListenersRow {
	rows := make([]db.ListNotificationListenersRow, n)
	for i := range rows {
		rows[i] = db.ListNotificationListenersRow{ID: uuid.New(), TenantID: uuid.New()}
	}
	slices.SortFunc(rows, func(a, b db.ListNotificationListenersRow) int {
		switch {
		case a.ID.String() < b.ID.String():
			return -1
		case a.ID.String() > b.ID.String():
			return 1
		}
		return 0
	})
	return rows
}

func TestRestoreNotificationConsumersEnsuresEveryEnabledListenerAcrossPages(t *testing.T) {
	store := &enabledStore{rows: enabledRows(restorePageSize + 3)}
	consumers := &recordingConsumers{}
	svc, err := NewService(Options{Store: store, Notifications: consumers, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)

	ensured, err := svc.RestoreNotificationConsumers(t.Context())
	require.NoError(t, err)
	assert.Equal(t, restorePageSize+3, ensured)
	assert.Equal(t, 2, store.pages)
	want := make([]uuid.UUID, len(store.rows))
	for i, row := range store.rows {
		want[i] = row.ID
	}
	assert.Equal(t, want, consumers.ensured)
}

func TestRestoreNotificationConsumersGoesOnPastAFailure(t *testing.T) {
	store := &enabledStore{rows: enabledRows(3)}
	consumers := &recordingConsumers{fail: map[uuid.UUID]bool{store.rows[0].ID: true}}
	svc, err := NewService(Options{Store: store, Notifications: consumers, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)

	ensured, err := svc.RestoreNotificationConsumers(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "1 failed")
	assert.Equal(t, 2, ensured)
	assert.Equal(t, []uuid.UUID{store.rows[1].ID, store.rows[2].ID}, consumers.ensured)
}

func TestRestoreNotificationConsumersNeedsAConsumerManager(t *testing.T) {
	svc := newTestService(t, &enabledStore{})
	_, err := svc.RestoreNotificationConsumers(t.Context())
	require.ErrorIs(t, err, ErrNotificationsUnavailable)
}
