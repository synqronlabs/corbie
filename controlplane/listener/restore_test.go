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

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

// enabledStore pages through a fixed set of enabled listeners, in id order, as the query does.
// A listener in deleted is gone by the time it is read back, as if Delete ran mid-restore.
type enabledStore struct {
	fakeStore
	rows    []db.ListNotificationListenersRow
	deleted map[uuid.UUID]bool
	pages   int
}

func (s *enabledStore) GetListenerByTenant(_ context.Context, arg db.GetListenerByTenantParams) (db.Listener, error) {
	if s.deleted[arg.ID] {
		return db.Listener{}, pgx.ErrNoRows
	}
	return db.Listener{ID: arg.ID, TenantID: arg.TenantID}, nil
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

// recordingConsumers records each ensured and removed listener and fails the ones in fail.
type recordingConsumers struct {
	ensured []uuid.UUID
	removed []uuid.UUID
	fail    map[uuid.UUID]bool
}

func (r *recordingConsumers) EnsureListenerConsumer(_ context.Context, _, listenerID uuid.UUID) error {
	if r.fail[listenerID] {
		return errors.New("tier unavailable")
	}
	r.ensured = append(r.ensured, listenerID)
	return nil
}

func (r *recordingConsumers) DeleteListenerConsumer(_ context.Context, listenerID uuid.UUID) error {
	r.removed = append(r.removed, listenerID)
	return nil
}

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

func TestRestoreNotificationConsumersGoesOnToLaterPagesPastAFailure(t *testing.T) {
	store := &enabledStore{rows: enabledRows(restorePageSize + 3)}
	consumers := &recordingConsumers{fail: map[uuid.UUID]bool{store.rows[0].ID: true}}
	svc, err := NewService(Options{Store: store, Notifications: consumers, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)

	ensured, err := svc.RestoreNotificationConsumers(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "1 failed")
	assert.Equal(t, restorePageSize+2, ensured)
	assert.Equal(t, 2, store.pages)
	assert.Equal(t, store.rows[len(store.rows)-1].ID, consumers.ensured[len(consumers.ensured)-1])
}

func TestRestoreNotificationConsumersStopsWhenTheContextEnds(t *testing.T) {
	store := &enabledStore{rows: enabledRows(3)}
	consumers := &recordingConsumers{}
	svc, err := NewService(Options{Store: store, Notifications: consumers, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = svc.RestoreNotificationConsumers(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, consumers.ensured)
}

func TestRestoreNotificationConsumersRemovesTheConsumerOfAListenerDeletedMidRestore(t *testing.T) {
	store := &enabledStore{rows: enabledRows(3)}
	gone := store.rows[1].ID
	store.deleted = map[uuid.UUID]bool{gone: true}
	consumers := &recordingConsumers{}
	svc, err := NewService(Options{Store: store, Notifications: consumers, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)

	ensured, err := svc.RestoreNotificationConsumers(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, ensured)
	assert.Equal(t, []uuid.UUID{gone}, consumers.removed)
}

func TestRestoreNotificationConsumersNeedsAConsumerManager(t *testing.T) {
	svc := newTestService(t, &enabledStore{})
	_, err := svc.RestoreNotificationConsumers(t.Context())
	require.ErrorIs(t, err, ErrNotificationsUnavailable)
}
