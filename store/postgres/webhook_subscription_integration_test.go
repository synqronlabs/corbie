// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

func constraintOf(t *testing.T, err error) string {
	t.Helper()
	var pgErr *pgconn.PgError
	require.True(t, errors.As(err, &pgErr), "want a Postgres error, got %v", err)
	return pgErr.ConstraintName
}

// TestIntegrationWebhookSubscriptions holds the database to the rules the control plane also
// checks: a subscription joins a listener and an active endpoint of its own workspace, each
// endpoint once per listener, with a valid set of event types; an endpoint a subscription delivers
// to cannot be deactivated or deleted; and deleting a listener removes its subscriptions.
func TestIntegrationWebhookSubscriptions(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	newTenant := func(slug string) uuid.UUID {
		tenant, err := q.CreateTenant(ctx, slug)
		require.NoError(t, err)
		return tenant.ID
	}
	newListener := func(tenantID uuid.UUID, name string) uuid.UUID {
		listener, err := q.CreateListener(ctx, db.CreateListenerParams{
			TenantID: tenantID, DisplayName: name, ListenerType: "mta", StreamType: "transactional",
		})
		require.NoError(t, err)
		return listener.ID
	}
	newEndpoint := func(tenantID uuid.UUID, ref string, active bool) uuid.UUID {
		id := uuid.New()
		_, err := q.CreateWebhookEndpoint(ctx, db.CreateWebhookEndpointParams{
			ID: id, TenantID: tenantID, WebhookRef: ref, DisplayName: ref,
			TargetUrl: "https://hooks.example.com/" + ref, SigningKid: "k1", VaultPath: "tenants/" + ref,
		})
		require.NoError(t, err)
		if active {
			_, err = q.SetWebhookEndpointActiveByTenant(ctx, db.SetWebhookEndpointActiveByTenantParams{IsActive: true, ID: id, TenantID: tenantID})
			require.NoError(t, err)
		}
		return id
	}
	subscribe := func(tenantID, listenerID, endpointID uuid.UUID, eventTypes ...string) (db.WebhookSubscription, error) {
		return q.CreateWebhookSubscription(ctx, db.CreateWebhookSubscriptionParams{
			TenantID: tenantID, ListenerID: listenerID, WebhookEndpointID: endpointID, EventTypes: eventTypes,
		})
	}
	publishes := func(tenantID, listenerID uuid.UUID) bool {
		on, err := q.GetListenerPublishesNotifications(ctx, db.GetListenerPublishesNotificationsParams{ID: listenerID, TenantID: tenantID})
		require.NoError(t, err)
		return on
	}

	tenantID, otherTenantID := newTenant("hooks-a"), newTenant("hooks-b")
	listener := newListener(tenantID, "inbound")
	foreignListener := newListener(otherTenantID, "inbound")
	active := newEndpoint(tenantID, "active", true)
	second := newEndpoint(tenantID, "second", true)
	inactive := newEndpoint(tenantID, "inactive", false)
	foreign := newEndpoint(otherTenantID, "foreign", true)

	t.Run("another workspace's endpoint is refused", func(t *testing.T) {
		_, err := subscribe(tenantID, listener, foreign, "*")
		require.Error(t, err)
		assert.Contains(t, []string{"webhook_subscription_endpoint_unavailable", "webhook_subscriptions_endpoint_fkey"}, constraintOf(t, err))
	})
	t.Run("another workspace's listener is refused", func(t *testing.T) {
		_, err := subscribe(tenantID, foreignListener, active, "*")
		require.Error(t, err)
		assert.Equal(t, "webhook_subscriptions_listener_fkey", constraintOf(t, err))
	})
	t.Run("an inactive endpoint is refused", func(t *testing.T) {
		_, err := subscribe(tenantID, listener, inactive, "*")
		require.Error(t, err)
		assert.Equal(t, "webhook_subscription_endpoint_unavailable", constraintOf(t, err))
	})
	t.Run("event types must be a valid selection", func(t *testing.T) {
		for _, eventTypes := range [][]string{{}, {"*", "fault"}, {"delivered"}} {
			_, err := subscribe(tenantID, listener, active, eventTypes...)
			require.Error(t, err, "%v", eventTypes)
			assert.Equal(t, "webhook_subscriptions_event_types_check", constraintOf(t, err), "%v", eventTypes)
		}
	})
	t.Run("a listener without notifications or subscriptions publishes nothing", func(t *testing.T) {
		assert.False(t, publishes(tenantID, listener))
	})

	first, err := subscribe(tenantID, listener, active, "*")
	require.NoError(t, err)
	_, err = subscribe(tenantID, listener, second, "accepted", "fault")
	require.NoError(t, err)

	t.Run("a subscription makes the listener publish", func(t *testing.T) {
		assert.True(t, publishes(tenantID, listener))
	})
	t.Run("an endpoint is subscribed once per listener", func(t *testing.T) {
		_, err := subscribe(tenantID, listener, active, "fault")
		require.Error(t, err)
		assert.Equal(t, "webhook_subscriptions_listener_endpoint_key", constraintOf(t, err))
	})
	t.Run("the subscriptions are listed for delivery with their endpoints", func(t *testing.T) {
		rows, err := q.ListWebhookSubscriptionTargets(ctx)
		require.NoError(t, err)
		require.Len(t, rows, 2)
		byEndpoint := map[uuid.UUID]db.ListWebhookSubscriptionTargetsRow{rows[0].WebhookID: rows[0], rows[1].WebhookID: rows[1]}
		assert.Equal(t, first.ID, byEndpoint[active].SubscriptionID)
		assert.Equal(t, []string{"*"}, byEndpoint[active].EventTypes)
		assert.Equal(t, []string{"accepted", "fault"}, byEndpoint[second].EventTypes)
		assert.Equal(t, "tenants/active", byEndpoint[active].VaultPath)
		assert.Equal(t, listener, byEndpoint[second].ListenerID)
	})
	t.Run("the reference is counted", func(t *testing.T) {
		count, err := q.CountWebhookEndpointReferences(ctx, db.CountWebhookEndpointReferencesParams{TenantID: tenantID, WebhookRef: "active"})
		require.NoError(t, err)
		assert.Equal(t, int64(1), count)
	})
	t.Run("a referenced endpoint cannot be deactivated", func(t *testing.T) {
		_, err := q.SetWebhookEndpointActiveByTenant(ctx, db.SetWebhookEndpointActiveByTenantParams{IsActive: false, ID: active, TenantID: tenantID})
		require.Error(t, err)
		assert.Equal(t, "tenant_resource_referenced", constraintOf(t, err))
	})
	t.Run("a referenced endpoint cannot be deleted", func(t *testing.T) {
		_, err := q.DeleteWebhookEndpointByTenant(ctx, db.DeleteWebhookEndpointByTenantParams{ID: active, TenantID: tenantID})
		require.Error(t, err)
		assert.Equal(t, "webhook_subscriptions_endpoint_fkey", constraintOf(t, err))
	})
	t.Run("the event types can change", func(t *testing.T) {
		row, err := q.UpdateWebhookSubscriptionEventTypes(ctx, db.UpdateWebhookSubscriptionEventTypesParams{
			EventTypes: []string{"attempt"}, ID: first.ID, ListenerID: listener, TenantID: tenantID,
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"attempt"}, row.EventTypes)
	})
	t.Run("another workspace cannot reach the subscription", func(t *testing.T) {
		deleted, err := q.DeleteWebhookSubscriptionByListener(ctx, db.DeleteWebhookSubscriptionByListenerParams{
			ID: first.ID, ListenerID: listener, TenantID: otherTenantID,
		})
		require.NoError(t, err)
		assert.Zero(t, deleted)
	})
	t.Run("deleting the subscription frees the endpoint", func(t *testing.T) {
		deleted, err := q.DeleteWebhookSubscriptionByListener(ctx, db.DeleteWebhookSubscriptionByListenerParams{
			ID: first.ID, ListenerID: listener, TenantID: tenantID,
		})
		require.NoError(t, err)
		assert.Equal(t, int64(1), deleted)
		_, err = q.SetWebhookEndpointActiveByTenant(ctx, db.SetWebhookEndpointActiveByTenantParams{IsActive: false, ID: active, TenantID: tenantID})
		require.NoError(t, err)
	})
	t.Run("deleting the listener removes its subscriptions", func(t *testing.T) {
		_, err := q.DeleteListenerByTenant(ctx, db.DeleteListenerByTenantParams{ID: listener, TenantID: tenantID})
		require.NoError(t, err)
		rows, err := q.ListWebhookSubscriptionTargets(ctx)
		require.NoError(t, err)
		assert.Empty(t, rows)
		existing, err := q.ListExistingWebhookSubscriptionIDs(ctx, []uuid.UUID{first.ID})
		require.NoError(t, err)
		assert.Empty(t, existing)
	})
}
