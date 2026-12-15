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

// convergeStore pages through a fixed set of enabled listeners, in id order, as the query does,
// and reports the listeners in live as existing.
type convergeStore struct {
	fakeStore
	enabled []db.ListNotificationListenersRow
	live    map[uuid.UUID]bool
	pages   int
	checked int
}

func (s *convergeStore) ListNotificationListeners(_ context.Context, arg db.ListNotificationListenersParams) ([]db.ListNotificationListenersRow, error) {
	s.pages++
	var page []db.ListNotificationListenersRow
	for _, row := range s.enabled {
		if row.ID.String() > arg.AfterID.String() && len(page) < int(arg.Limit) {
			page = append(page, row)
		}
	}
	return page, nil
}

func (s *convergeStore) ListExistingListenerIDs(_ context.Context, ids []uuid.UUID) ([]uuid.UUID, error) {
	s.checked++
	var live []uuid.UUID
	for _, id := range ids {
		if s.live[id] {
			live = append(live, id)
		}
	}
	return live, nil
}

// fakeConsumers holds the consumers that exist, keyed by listener with whether each is current,
// records what is ensured and removed, and fails to ensure the listeners in fail.
type fakeConsumers struct {
	existing map[uuid.UUID]bool
	ensured  []uuid.UUID
	removed  []uuid.UUID
	fail     map[uuid.UUID]bool
	failDel  map[uuid.UUID]bool
	listErr  error
}

func (f *fakeConsumers) EnsureListenerConsumer(_ context.Context, _, listenerID uuid.UUID) error {
	if f.fail[listenerID] {
		return errors.New("tier unavailable")
	}
	f.ensured = append(f.ensured, listenerID)
	return nil
}

func (f *fakeConsumers) DeleteListenerConsumer(_ context.Context, listenerID uuid.UUID) error {
	if f.failDel[listenerID] {
		return errors.New("tier unavailable")
	}
	f.removed = append(f.removed, listenerID)
	return nil
}

func (f *fakeConsumers) ListenerConsumers(context.Context) (map[uuid.UUID]bool, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.existing, nil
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

func newConvergeService(t *testing.T, store Store, consumers NotificationConsumers) *Service {
	t.Helper()
	svc, err := NewService(Options{Store: store, Notifications: consumers, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	return svc
}

func TestConvergeEnsuresMissingAndOutdatedConsumersAcrossPages(t *testing.T) {
	store := &convergeStore{enabled: enabledRows(convergePageSize + 2)}
	current, outdated := store.enabled[0].ID, store.enabled[convergePageSize].ID
	consumers := &fakeConsumers{existing: map[uuid.UUID]bool{current: true, outdated: false}}

	summary, err := newConvergeService(t, store, consumers).ConvergeNotificationConsumers(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, store.pages)
	assert.Equal(t, Convergence{Enabled: convergePageSize + 2, Ensured: convergePageSize + 1}, summary)
	assert.NotContains(t, consumers.ensured, current, "a current consumer is left alone")
	assert.Contains(t, consumers.ensured, outdated, "an outdated consumer is brought up to date")
	assert.Equal(t, 0, store.checked, "no consumer needs its listener checked")
}

func TestConvergeGoesOnPastAFailure(t *testing.T) {
	store := &convergeStore{enabled: enabledRows(3)}
	broken := store.enabled[0].ID
	consumers := &fakeConsumers{fail: map[uuid.UUID]bool{broken: true}}

	summary, err := newConvergeService(t, store, consumers).ConvergeNotificationConsumers(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), broken.String())
	assert.Equal(t, Convergence{Enabled: 3, Ensured: 2, Failed: 1}, summary)
	assert.ElementsMatch(t, []uuid.UUID{store.enabled[1].ID, store.enabled[2].ID}, consumers.ensured)
}

func TestConvergeRemovesOnlyTheConsumersOfDeletedListeners(t *testing.T) {
	store := &convergeStore{enabled: enabledRows(1)}
	enabled, disabled, deleted := store.enabled[0].ID, uuid.New(), uuid.New()
	store.live = map[uuid.UUID]bool{enabled: true, disabled: true}
	consumers := &fakeConsumers{existing: map[uuid.UUID]bool{enabled: true, disabled: true, deleted: true}}

	summary, err := newConvergeService(t, store, consumers).ConvergeNotificationConsumers(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Convergence{Enabled: 1, Pruned: 1}, summary)
	assert.Equal(t, []uuid.UUID{deleted}, consumers.removed, "a disabled listener keeps its consumer")
}

func TestConvergeRemovesTheOtherConsumersPastAFailedRemoval(t *testing.T) {
	store := &convergeStore{}
	stuck, gone := uuid.New(), uuid.New()
	consumers := &fakeConsumers{
		existing: map[uuid.UUID]bool{stuck: true, gone: true},
		failDel:  map[uuid.UUID]bool{stuck: true},
	}

	summary, err := newConvergeService(t, store, consumers).ConvergeNotificationConsumers(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), stuck.String())
	assert.Equal(t, 1, summary.Pruned)
	assert.Equal(t, []uuid.UUID{gone}, consumers.removed, "one consumer's failure does not hold back the next")
}

func TestConvergeStopsWhenTheConsumersCannotBeListed(t *testing.T) {
	store := &convergeStore{enabled: enabledRows(2)}
	consumers := &fakeConsumers{listErr: errors.New("tier unavailable")}

	_, err := newConvergeService(t, store, consumers).ConvergeNotificationConsumers(t.Context())
	require.Error(t, err)
	assert.Empty(t, consumers.ensured)
	assert.Equal(t, 0, store.pages)
}

func TestConvergeStopsWhenTheContextEnds(t *testing.T) {
	store := &convergeStore{enabled: enabledRows(3)}
	consumers := &fakeConsumers{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := newConvergeService(t, store, consumers).ConvergeNotificationConsumers(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, consumers.ensured)
}

func TestConvergeNeedsAConsumerManager(t *testing.T) {
	svc := newTestService(t, &convergeStore{})
	_, err := svc.ConvergeNotificationConsumers(t.Context())
	require.ErrorIs(t, err, ErrNotificationsUnavailable)
}
