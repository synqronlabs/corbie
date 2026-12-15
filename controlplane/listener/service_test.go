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
	// endpoints are the workspace's webhook endpoints by ID; written is the last notification
	// setting written.
	endpoints map[uuid.UUID]db.WebhookEndpoint
	written   *db.SetListenerNotificationsByTenantParams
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

func (f *fakeStore) SetListenerNotificationsByTenant(_ context.Context, arg db.SetListenerNotificationsByTenantParams) (db.Listener, error) {
	f.written = &arg
	row := f.listener
	row.NotificationsEnabled, row.NotificationWebhookID = arg.NotificationsEnabled, arg.NotificationWebhookID
	return row, f.rowErr
}

func (f *fakeStore) GetWebhookEndpointByTenant(_ context.Context, arg db.GetWebhookEndpointByTenantParams) (db.WebhookEndpoint, error) {
	endpoint, ok := f.endpoints[arg.ID]
	if !ok || endpoint.TenantID != arg.TenantID {
		return db.WebhookEndpoint{}, pgx.ErrNoRows
	}
	return endpoint, nil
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

// fakeConsumers records the consumer changes the service makes.
type fakeConsumers struct {
	calls []string
}

func (f *fakeConsumers) EnsureListenerConsumer(context.Context, uuid.UUID, uuid.UUID) error {
	f.calls = append(f.calls, "ensure notify")
	return nil
}

func (f *fakeConsumers) DeleteListenerConsumer(context.Context, uuid.UUID) error {
	f.calls = append(f.calls, "delete notify")
	return nil
}

func (f *fakeConsumers) EnsureWebhookConsumer(context.Context, uuid.UUID, uuid.UUID) error {
	f.calls = append(f.calls, "ensure hook")
	return nil
}

func (f *fakeConsumers) DeleteWebhookConsumer(context.Context, uuid.UUID) error {
	f.calls = append(f.calls, "delete hook")
	return nil
}

// webhookFixture is a listener of workspace with one active and one inactive webhook endpoint.
type webhookFixture struct {
	workspace         tenant.Tenant
	store             *fakeStore
	consumers         *fakeConsumers
	svc               *Service
	active, inactive  uuid.UUID
	otherWorkspaceHit uuid.UUID
}

func newWebhookFixture(t *testing.T, current db.Listener) webhookFixture {
	t.Helper()
	f := webhookFixture{workspace: tenant.Tenant{ID: uuid.New()}, active: uuid.New(), inactive: uuid.New(), otherWorkspaceHit: uuid.New()}
	current.TenantID = f.workspace.ID
	f.store = &fakeStore{listener: current, endpoints: map[uuid.UUID]db.WebhookEndpoint{
		f.active:            {ID: f.active, TenantID: f.workspace.ID, IsActive: true},
		f.inactive:          {ID: f.inactive, TenantID: f.workspace.ID, IsActive: false},
		f.otherWorkspaceHit: {ID: f.otherWorkspaceHit, TenantID: uuid.New(), IsActive: true},
	}}
	f.consumers = &fakeConsumers{}
	svc, err := NewService(Options{Store: f.store, Notifications: f.consumers, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	f.svc = svc
	return f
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

func TestSetNotificationsSetsAWebhookAfterCreatingItsConsumer(t *testing.T) {
	f := newWebhookFixture(t, db.Listener{ID: uuid.New()})

	setting, err := f.svc.SetNotifications(context.Background(), f.workspace, f.store.listener.ID, NotificationUpdate{
		Enabled: true, SetWebhook: true, WebhookEndpointID: &f.active,
	})

	require.NoError(t, err)
	assert.Equal(t, []string{"ensure notify", "ensure hook"}, f.consumers.calls)
	require.NotNil(t, setting.WebhookEndpointID)
	assert.Equal(t, f.active, *setting.WebhookEndpointID)
}

func TestSetNotificationsKeepsTheWebhookWhenTheUpdateOmitsIt(t *testing.T) {
	current := uuid.New()
	f := newWebhookFixture(t, db.Listener{ID: uuid.New(), NotificationsEnabled: true})
	f.store.endpoints[current] = db.WebhookEndpoint{ID: current, TenantID: f.workspace.ID, IsActive: true}
	f.store.listener.NotificationWebhookID = &current

	setting, err := f.svc.SetNotifications(context.Background(), f.workspace, f.store.listener.ID, NotificationUpdate{Enabled: true})

	require.NoError(t, err)
	require.NotNil(t, f.store.written.NotificationWebhookID)
	assert.Equal(t, current, *f.store.written.NotificationWebhookID)
	assert.Equal(t, current, *setting.WebhookEndpointID)
	assert.Equal(t, []string{"ensure hook"}, f.consumers.calls, "an existing webhook's consumer is re-ensured")
}

func TestSetNotificationsRemovesTheWebhookAndThenItsConsumer(t *testing.T) {
	current := uuid.New()
	f := newWebhookFixture(t, db.Listener{ID: uuid.New(), NotificationsEnabled: true})
	f.store.listener.NotificationWebhookID = &current

	setting, err := f.svc.SetNotifications(context.Background(), f.workspace, f.store.listener.ID, NotificationUpdate{
		Enabled: true, SetWebhook: true,
	})

	require.NoError(t, err)
	assert.Nil(t, f.store.written.NotificationWebhookID)
	assert.Nil(t, setting.WebhookEndpointID)
	assert.Equal(t, []string{"delete hook"}, f.consumers.calls)
}

func TestSetNotificationsRefusesAnUnavailableWebhook(t *testing.T) {
	f := newWebhookFixture(t, db.Listener{ID: uuid.New()})
	for name, id := range map[string]uuid.UUID{
		"inactive":            f.inactive,
		"another workspace's": f.otherWorkspaceHit,
		"unknown":             uuid.New(),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.svc.SetNotifications(context.Background(), f.workspace, f.store.listener.ID, NotificationUpdate{
				Enabled: true, SetWebhook: true, WebhookEndpointID: &id,
			})
			require.ErrorIs(t, err, ErrWebhookUnavailable)
		})
	}
	assert.Empty(t, f.consumers.calls, "nothing is created for a refused update")
	assert.Nil(t, f.store.written)
}

func TestDeleteRemovesBothConsumers(t *testing.T) {
	f := newWebhookFixture(t, db.Listener{ID: uuid.New()})
	require.NoError(t, f.svc.Delete(context.Background(), f.workspace, f.store.listener.ID))
	assert.Equal(t, []string{"delete notify", "delete hook"}, f.consumers.calls)
}
