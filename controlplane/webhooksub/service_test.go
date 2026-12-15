// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooksub

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"corbie.sh/bus"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

// txRunner runs a transaction closure against the same mock querier.
type txRunner struct{ queries db.Querier }

func (r txRunner) RunInTx(_ context.Context, fn func(db.Querier) error) error { return fn(r.queries) }

// fakeConsumers holds the consumers that exist and records what is ensured and removed.
type fakeConsumers struct {
	existing  map[uuid.UUID]bool
	ensured   []bus.SubscriptionConsumer
	removed   []uuid.UUID
	ensureErr error
	deleteErr error
	failDel   map[uuid.UUID]bool
	listErr   error
}

func (f *fakeConsumers) EnsureSubscriptionConsumer(_ context.Context, sub bus.SubscriptionConsumer) error {
	if f.ensureErr != nil {
		return f.ensureErr
	}
	f.ensured = append(f.ensured, sub)
	return nil
}

func (f *fakeConsumers) DeleteSubscriptionConsumer(_ context.Context, id uuid.UUID) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if f.failDel[id] {
		return errors.New("hub unavailable")
	}
	f.removed = append(f.removed, id)
	return nil
}

func (f *fakeConsumers) SubscriptionConsumers(context.Context) (map[uuid.UUID]bool, error) {
	return f.existing, f.listErr
}

func newTestService(t *testing.T, q db.Querier, consumers Consumers) *Service {
	t.Helper()
	svc, err := NewService(Options{Store: q, Tx: txRunner{queries: q}, Consumers: consumers, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	return svc
}

func TestNormalizeEventTypes(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want []string
	}{
		{in: []string{"*"}, want: []string{"*"}},
		{in: []string{"*", "*"}, want: []string{"*"}},
		{in: []string{"fault", "accepted", "fault"}, want: []string{"accepted", "fault"}},
		{in: []string{"attempt"}, want: []string{"attempt"}},
	} {
		got, err := normalizeEventTypes(tc.in)
		require.NoError(t, err, "%v", tc.in)
		assert.Equal(t, tc.want, got, "%v", tc.in)
	}
	for _, bad := range [][]string{nil, {}, {"*", "fault"}, {"delivered"}, {"Accepted"}} {
		_, err := normalizeEventTypes(bad)
		var invalid *api.ValidationError
		require.ErrorAs(t, err, &invalid, "%v", bad)
	}
}

// createCase is a create request against a workspace's listener and endpoint.
type createCase struct {
	t                    tenant.Tenant
	listenerID, endpoint uuid.UUID
}

func newCreateCase() createCase {
	return createCase{t: tenant.Tenant{ID: uuid.New()}, listenerID: uuid.New(), endpoint: uuid.New()}
}

// expectChecks expects the listener lock, the endpoint read, and the quota check, with the endpoint
// as given and room under the quota.
func (c createCase) expectChecks(q *dbmocks.MockQuerier, endpoint db.WebhookEndpoint, endpointErr error) {
	q.EXPECT().LockListenerForWebhookSubscriptionCreate(mock.Anything, db.LockListenerForWebhookSubscriptionCreateParams{
		ListenerID: c.listenerID, TenantID: c.t.ID,
	}).Return(c.listenerID, nil).Once()
	q.EXPECT().GetWebhookEndpointByTenant(mock.Anything, db.GetWebhookEndpointByTenantParams{ID: c.endpoint, TenantID: c.t.ID}).
		Return(endpoint, endpointErr).Once()
}

func (c createCase) expectQuota(q *dbmocks.MockQuerier, limit int32, count int64) {
	q.EXPECT().GetEffectiveTenantQuotas(mock.Anything, c.t.ID).
		Return(db.GetEffectiveTenantQuotasRow{MaxWebhookSubscriptionsPerListener: limit}, nil).Once()
	q.EXPECT().CountWebhookSubscriptionsByListener(mock.Anything, c.listenerID).Return(count, nil).Maybe()
	q.EXPECT().GetTenantQuotaUsage(mock.Anything, c.t.ID).Return(db.GetTenantQuotaUsageRow{}, nil).Maybe()
}

func TestCreateStoresNormalizedTypesAndEnsuresTheConsumer(t *testing.T) {
	c := newCreateCase()
	q := dbmocks.NewMockQuerier(t)
	c.expectChecks(q, db.WebhookEndpoint{ID: c.endpoint, IsActive: true}, nil)
	c.expectQuota(q, 10, 9)
	created := db.WebhookSubscription{
		ID: uuid.New(), TenantID: c.t.ID, ListenerID: c.listenerID, WebhookEndpointID: c.endpoint,
		EventTypes: []string{"accepted", "fault"}, CreatedAt: time.Now(),
	}
	q.EXPECT().CreateWebhookSubscription(mock.Anything, db.CreateWebhookSubscriptionParams{
		TenantID: c.t.ID, ListenerID: c.listenerID, WebhookEndpointID: c.endpoint, EventTypes: []string{"accepted", "fault"},
	}).Return(created, nil).Once()
	consumers := &fakeConsumers{}

	row, err := newTestService(t, q, consumers).Create(t.Context(), c.t, c.listenerID, CreateInput{
		WebhookEndpointID: c.endpoint, EventTypes: []string{"fault", "accepted"},
	})
	require.NoError(t, err)
	assert.Equal(t, created, row)
	assert.Equal(t, []bus.SubscriptionConsumer{{
		ID: created.ID, TenantID: c.t.ID, ListenerID: c.listenerID, CreatedAt: created.CreatedAt,
	}}, consumers.ensured)
}

func TestCreateSucceedsWhenTheConsumerCannotBeCreatedYet(t *testing.T) {
	c := newCreateCase()
	q := dbmocks.NewMockQuerier(t)
	c.expectChecks(q, db.WebhookEndpoint{ID: c.endpoint, IsActive: true}, nil)
	c.expectQuota(q, -1, 0)
	q.EXPECT().CreateWebhookSubscription(mock.Anything, mock.Anything).Return(db.WebhookSubscription{ID: uuid.New()}, nil).Once()

	_, err := newTestService(t, q, &fakeConsumers{ensureErr: errors.New("hub unavailable")}).
		Create(t.Context(), c.t, c.listenerID, CreateInput{WebhookEndpointID: c.endpoint, EventTypes: []string{"*"}})
	require.NoError(t, err, "the convergence pass creates the consumer later")
}

func TestCreateRefusesAnUnavailableEndpoint(t *testing.T) {
	for name, endpoint := range map[string]struct {
		row db.WebhookEndpoint
		err error
	}{
		"missing or another workspace's": {err: pgx.ErrNoRows},
		"inactive":                       {row: db.WebhookEndpoint{IsActive: false}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCreateCase()
			q := dbmocks.NewMockQuerier(t)
			c.expectChecks(q, endpoint.row, endpoint.err)
			consumers := &fakeConsumers{}

			_, err := newTestService(t, q, consumers).Create(t.Context(), c.t, c.listenerID, CreateInput{
				WebhookEndpointID: c.endpoint, EventTypes: []string{"*"},
			})
			require.ErrorIs(t, err, ErrEndpointUnavailable)
			assert.Empty(t, consumers.ensured)
		})
	}
}

func TestCreateRefusesAMissingListener(t *testing.T) {
	c := newCreateCase()
	q := dbmocks.NewMockQuerier(t)
	q.EXPECT().LockListenerForWebhookSubscriptionCreate(mock.Anything, mock.Anything).Return(uuid.Nil(), pgx.ErrNoRows).Once()

	_, err := newTestService(t, q, &fakeConsumers{}).Create(t.Context(), c.t, c.listenerID, CreateInput{
		WebhookEndpointID: c.endpoint, EventTypes: []string{"*"},
	})
	require.ErrorIs(t, err, ErrListenerNotFound)
}

func TestCreateRefusesAListenerAtItsQuota(t *testing.T) {
	c := newCreateCase()
	q := dbmocks.NewMockQuerier(t)
	c.expectChecks(q, db.WebhookEndpoint{ID: c.endpoint, IsActive: true}, nil)
	c.expectQuota(q, 10, 10)

	_, err := newTestService(t, q, &fakeConsumers{}).Create(t.Context(), c.t, c.listenerID, CreateInput{
		WebhookEndpointID: c.endpoint, EventTypes: []string{"*"},
	})
	require.ErrorIs(t, err, ErrQuotaExceeded)
}

func TestCreateMapsTheDatabaseRefusals(t *testing.T) {
	for constraint, want := range map[string]error{
		constraintListenerEndpoint:    ErrAlreadyExists,
		constraintEndpointForeignKey:  ErrEndpointUnavailable,
		constraintEndpointUnavailable: ErrEndpointUnavailable,
	} {
		t.Run(constraint, func(t *testing.T) {
			c := newCreateCase()
			q := dbmocks.NewMockQuerier(t)
			c.expectChecks(q, db.WebhookEndpoint{ID: c.endpoint, IsActive: true}, nil)
			c.expectQuota(q, -1, 0)
			q.EXPECT().CreateWebhookSubscription(mock.Anything, mock.Anything).
				Return(db.WebhookSubscription{}, &pgconn.PgError{Code: "23503", ConstraintName: constraint}).Once()

			_, err := newTestService(t, q, &fakeConsumers{}).Create(t.Context(), c.t, c.listenerID, CreateInput{
				WebhookEndpointID: c.endpoint, EventTypes: []string{"*"},
			})
			require.ErrorIs(t, err, want)
		})
	}
}

func TestCreateRefusesInvalidEventTypesBeforeReadingAnything(t *testing.T) {
	c := newCreateCase()
	_, err := newTestService(t, dbmocks.NewMockQuerier(t), &fakeConsumers{}).Create(t.Context(), c.t, c.listenerID, CreateInput{
		WebhookEndpointID: c.endpoint, EventTypes: []string{"*", "fault"},
	})
	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
}

func TestReplaceUpdatesOnlyTheEventTypes(t *testing.T) {
	c := newCreateCase()
	id := uuid.New()
	q := dbmocks.NewMockQuerier(t)
	q.EXPECT().GetListenerByTenant(mock.Anything, db.GetListenerByTenantParams{ID: c.listenerID, TenantID: c.t.ID}).
		Return(db.Listener{ID: c.listenerID}, nil).Once()
	q.EXPECT().UpdateWebhookSubscriptionEventTypes(mock.Anything, db.UpdateWebhookSubscriptionEventTypesParams{
		EventTypes: []string{"attempt"}, ID: id, ListenerID: c.listenerID, TenantID: c.t.ID,
	}).Return(db.WebhookSubscription{ID: id, EventTypes: []string{"attempt"}}, nil).Once()
	consumers := &fakeConsumers{}

	row, err := newTestService(t, q, consumers).Replace(t.Context(), c.t, c.listenerID, id, []string{"attempt", "attempt"})
	require.NoError(t, err)
	assert.Equal(t, []string{"attempt"}, row.EventTypes)
	assert.Empty(t, consumers.ensured, "changing the event types touches no consumer")
}

func TestReplaceReportsAMissingSubscription(t *testing.T) {
	c := newCreateCase()
	q := dbmocks.NewMockQuerier(t)
	q.EXPECT().GetListenerByTenant(mock.Anything, mock.Anything).Return(db.Listener{}, nil).Once()
	q.EXPECT().UpdateWebhookSubscriptionEventTypes(mock.Anything, mock.Anything).Return(db.WebhookSubscription{}, pgx.ErrNoRows).Once()

	_, err := newTestService(t, q, &fakeConsumers{}).Replace(t.Context(), c.t, c.listenerID, uuid.New(), []string{"*"})
	require.ErrorIs(t, err, ErrNotFound)
}

func TestDeleteRemovesTheRowThenTheConsumer(t *testing.T) {
	c := newCreateCase()
	id := uuid.New()
	q := dbmocks.NewMockQuerier(t)
	q.EXPECT().GetListenerByTenant(mock.Anything, mock.Anything).Return(db.Listener{}, nil).Once()
	q.EXPECT().DeleteWebhookSubscriptionByListener(mock.Anything, db.DeleteWebhookSubscriptionByListenerParams{
		ID: id, ListenerID: c.listenerID, TenantID: c.t.ID,
	}).Return(int64(1), nil).Once()
	consumers := &fakeConsumers{}

	require.NoError(t, newTestService(t, q, consumers).Delete(t.Context(), c.t, c.listenerID, id))
	assert.Equal(t, []uuid.UUID{id}, consumers.removed)
}

func TestDeleteSucceedsWhenTheConsumerCannotBeRemovedYet(t *testing.T) {
	c := newCreateCase()
	q := dbmocks.NewMockQuerier(t)
	q.EXPECT().GetListenerByTenant(mock.Anything, mock.Anything).Return(db.Listener{}, nil).Once()
	q.EXPECT().DeleteWebhookSubscriptionByListener(mock.Anything, mock.Anything).Return(int64(1), nil).Once()

	err := newTestService(t, q, &fakeConsumers{deleteErr: errors.New("hub unavailable")}).Delete(t.Context(), c.t, c.listenerID, uuid.New())
	require.NoError(t, err, "the convergence pass removes the consumer later")
}

func TestDeleteReportsAMissingSubscription(t *testing.T) {
	c := newCreateCase()
	q := dbmocks.NewMockQuerier(t)
	q.EXPECT().GetListenerByTenant(mock.Anything, mock.Anything).Return(db.Listener{}, nil).Once()
	q.EXPECT().DeleteWebhookSubscriptionByListener(mock.Anything, mock.Anything).Return(int64(0), nil).Once()
	consumers := &fakeConsumers{}

	err := newTestService(t, q, consumers).Delete(t.Context(), c.t, c.listenerID, uuid.New())
	require.ErrorIs(t, err, ErrNotFound)
	assert.Empty(t, consumers.removed)
}

func TestOperationsRefuseAnotherWorkspacesListener(t *testing.T) {
	c := newCreateCase()
	q := dbmocks.NewMockQuerier(t)
	q.EXPECT().GetListenerByTenant(mock.Anything, db.GetListenerByTenantParams{ID: c.listenerID, TenantID: c.t.ID}).
		Return(db.Listener{}, pgx.ErrNoRows)
	svc := newTestService(t, q, &fakeConsumers{})

	_, err := svc.Get(t.Context(), c.t, c.listenerID, uuid.New())
	require.ErrorIs(t, err, ErrListenerNotFound)
	_, err = svc.List(t.Context(), c.t, c.listenerID, api.Page{})
	require.ErrorIs(t, err, ErrListenerNotFound)
	_, err = svc.Replace(t.Context(), c.t, c.listenerID, uuid.New(), []string{"*"})
	require.ErrorIs(t, err, ErrListenerNotFound)
	require.ErrorIs(t, svc.Delete(t.Context(), c.t, c.listenerID, uuid.New()), ErrListenerNotFound)
}
