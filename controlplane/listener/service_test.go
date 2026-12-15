// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package listener

import (
	"context"
	"log/slog"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// fakeStore answers the operations a test excercises; an unused method panics.
type fakeStore struct {
	created    *db.CreateListenerParams
	listener   db.Listener
	createdErr error
	rowErr     error
}

func (f *fakeStore) LockTenantForListenerCreate(context.Context, uuid.UUID) (uuid.UUID, error) {
	return uuid.Nil(), nil
}

func (f *fakeStore) CreateListener(_ context.Context, arg db.CreateListenerParams) (db.Listener, error) {
	f.created = &arg
	if f.createdErr != nil {
		return db.Listener{}, f.createdErr
	}
	return f.listener, nil
}

func (f *fakeStore) GetListenerByTenant(context.Context, db.GetListenerByTenantParams) (db.Listener, error) {
	return f.listener, f.rowErr
}

func (f *fakeStore) ListListenersByTenant(context.Context, db.ListListenersByTenantParams) ([]db.Listener, error) {
	return nil, nil
}

func (f *fakeStore) ListFilteredListenersByTenant(context.Context, db.ListFilteredListenersByTenantParams) ([]db.Listener, error) {
	return nil, nil
}

func (f *fakeStore) SetListenerDisplayNameByTenant(context.Context, db.SetListenerDisplayNameByTenantParams) (db.Listener, error) {
	return f.listener, f.rowErr
}

func (f *fakeStore) SetListenerRspamdScanningByTenant(context.Context, db.SetListenerRspamdScanningByTenantParams) (db.Listener, error) {
	return f.listener, f.rowErr
}

func (f *fakeStore) SetListenerNotificationsByTenant(context.Context, db.SetListenerNotificationsByTenantParams) (db.Listener, error) {
	return f.listener, f.rowErr
}

func (f *fakeStore) DeleteListenerByTenant(context.Context, db.DeleteListenerByTenantParams) (int64, error) {
	return 1, nil
}

func (f *fakeStore) ListNotificationListeners(context.Context, db.ListNotificationListenersParams) ([]db.ListNotificationListenersRow, error) {
	panic("unused")
}

func (f *fakeStore) ListExistingListenerIDs(context.Context, []uuid.UUID) ([]uuid.UUID, error) {
	panic("unused")
}

func newTestService(t *testing.T, store Store) *Service {
	t.Helper()
	svc, err := NewService(Options{Store: store, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	return svc
}

func TestCreateDefaultsRspamdScanningByListenerType(t *testing.T) {
	store := &fakeStore{}
	svc := newTestService(t, store)
	workspace := tenant.Tenant{ID: uuid.New()}

	_, err := svc.Create(context.Background(), workspace, CreateInput{
		DisplayName: "inbound", ListenerType: "mta", StreamType: "transactional",
	})
	require.NoError(t, err)
	assert.True(t, store.created.RspamdScanningEnabled, "an MTA listener scans by default")

	off := false
	_, err = svc.Create(context.Background(), workspace, CreateInput{
		DisplayName: "submission", ListenerType: "submission", StreamType: "transactional", RspamdScanning: &off,
	})
	require.NoError(t, err)
	assert.False(t, store.created.RspamdScanningEnabled)
}

func TestCreateRejectsRspamdOnSubmission(t *testing.T) {
	svc := newTestService(t, &fakeStore{})
	on := true
	_, err := svc.Create(context.Background(), tenant.Tenant{ID: uuid.New()}, CreateInput{
		DisplayName: "submission", ListenerType: "submission", StreamType: "transactional", RspamdScanning: &on,
	})
	require.Error(t, err)
}

func TestGetMapsNoRowsToNotFound(t *testing.T) {
	svc := newTestService(t, &fakeStore{rowErr: pgx.ErrNoRows})
	_, err := svc.Get(context.Background(), tenant.Tenant{ID: uuid.New()}, uuid.New())
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestNotificationCoordinatesComeFromTheStreamContract(t *testing.T) {
	listenerID, tenantID := uuid.New(), uuid.New()
	setting := toSetting(tenantID, db.Listener{ID: listenerID, NotificationsEnabled: true})
	assert.Equal(t, "tenant."+tenantID.String()+".listener."+listenerID.String()+".events.>", setting.Subject)
	assert.Equal(t, "notify-"+listenerID.String(), setting.Consumer)
}
