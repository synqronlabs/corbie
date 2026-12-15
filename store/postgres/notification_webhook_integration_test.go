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

// TestIntegrationListenerNotificationWebhook holds the database to the rules the control plane
// also checks: a listener delivers only to an active endpoint of its own workspace, and an
// endpoint a listener delivers to cannot be deactivated or deleted.
func TestIntegrationListenerNotificationWebhook(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	newTenant := func(slug string) uuid.UUID {
		tenant, err := q.CreateTenant(ctx, slug)
		require.NoError(t, err)
		return tenant.ID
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
	setWebhook := func(tenantID, listenerID uuid.UUID, webhookID *uuid.UUID) error {
		_, err := q.SetListenerNotificationsByTenant(ctx, db.SetListenerNotificationsByTenantParams{
			NotificationsEnabled: true, NotificationWebhookID: webhookID, ID: listenerID, TenantID: tenantID,
		})
		return err
	}

	tenantID, otherTenantID := newTenant("hooks-a"), newTenant("hooks-b")
	listener, err := q.CreateListener(ctx, db.CreateListenerParams{
		TenantID: tenantID, DisplayName: "inbound", ListenerType: "mta", StreamType: "transactional",
	})
	require.NoError(t, err)
	active := newEndpoint(tenantID, "active", true)
	inactive := newEndpoint(tenantID, "inactive", false)
	foreign := newEndpoint(otherTenantID, "foreign", true)

	t.Run("another workspace's endpoint is refused", func(t *testing.T) {
		err := setWebhook(tenantID, listener.ID, &foreign)
		require.Error(t, err)
		assert.Contains(t, []string{"listener_notification_webhook_unavailable", "listeners_notification_webhook_fkey"}, constraintOf(t, err))
	})
	t.Run("an inactive endpoint is refused", func(t *testing.T) {
		err := setWebhook(tenantID, listener.ID, &inactive)
		require.Error(t, err)
		assert.Equal(t, "listener_notification_webhook_unavailable", constraintOf(t, err))
	})

	require.NoError(t, setWebhook(tenantID, listener.ID, &active))

	t.Run("the webhook is listed for delivery", func(t *testing.T) {
		rows, err := q.ListNotificationWebhooks(ctx)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, tenantID, rows[0].TenantID)
		assert.Equal(t, listener.ID, rows[0].ListenerID)
		assert.Equal(t, active, rows[0].WebhookID)
		assert.Equal(t, "tenants/active", rows[0].VaultPath)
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
		assert.Equal(t, "listeners_notification_webhook_fkey", constraintOf(t, err))
	})
	t.Run("disabling notifications stops delivery but keeps the webhook", func(t *testing.T) {
		_, err := q.SetListenerNotificationsByTenant(ctx, db.SetListenerNotificationsByTenantParams{
			NotificationsEnabled: false, NotificationWebhookID: &active, ID: listener.ID, TenantID: tenantID,
		})
		require.NoError(t, err)
		rows, err := q.ListNotificationWebhooks(ctx)
		require.NoError(t, err)
		assert.Empty(t, rows)
	})
	t.Run("removing the webhook frees the endpoint", func(t *testing.T) {
		require.NoError(t, setWebhook(tenantID, listener.ID, nil))
		_, err := q.SetWebhookEndpointActiveByTenant(ctx, db.SetWebhookEndpointActiveByTenantParams{IsActive: false, ID: active, TenantID: tenantID})
		require.NoError(t, err)
	})
}
