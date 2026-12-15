// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package controlplane_test

import (
	"context"
	"log/slog"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/bus"
	"corbie.sh/controlplane/listener"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/controlplane/webhooksub"
	db "corbie.sh/store/postgres/gen"
)

// subscriptionConsumers holds the consumers that exist and records what is ensured and removed.
type subscriptionConsumers struct {
	existing map[uuid.UUID]bool
	ensured  []uuid.UUID
	removed  []uuid.UUID
}

func (c *subscriptionConsumers) EnsureSubscriptionConsumer(_ context.Context, sub bus.SubscriptionConsumer) error {
	c.ensured = append(c.ensured, sub.ID)
	return nil
}

func (c *subscriptionConsumers) DeleteSubscriptionConsumer(_ context.Context, id uuid.UUID) error {
	c.removed = append(c.removed, id)
	return nil
}

func (c *subscriptionConsumers) SubscriptionConsumers(context.Context) (map[uuid.UUID]bool, error) {
	return c.existing, nil
}

// endpoint creates an active webhook endpoint in the workspace.
func (f fixture) endpoint(t *testing.T, ws tenant.Tenant, ref string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	id := uuid.New()
	_, err := f.q.CreateWebhookEndpoint(ctx, db.CreateWebhookEndpointParams{
		ID: id, TenantID: ws.ID, WebhookRef: ref, DisplayName: ref,
		TargetUrl: "https://hooks.example.com/" + ref, SigningKid: "k1", VaultPath: "tenants/" + ref,
	})
	require.NoError(t, err)
	_, err = f.q.SetWebhookEndpointActiveByTenant(ctx, db.SetWebhookEndpointActiveByTenantParams{IsActive: true, ID: id, TenantID: ws.ID})
	require.NoError(t, err)
	return id
}

// Against Postgres: the listener's quota holds, another workspace's endpoint is refused, and the
// convergence pass ensures every subscription's consumer and removes those of a deleted listener.
func TestIntegrationWebhookSubscriptionsQuotaScopeAndConvergence(t *testing.T) {
	f := newFixture(t)
	_, err := f.pool.Exec(context.Background(), `
		UPDATE limit_profile_limits SET max_webhook_subscriptions_per_listener = 2
		WHERE profile_id = (SELECT id FROM limit_profiles WHERE is_default)`)
	require.NoError(t, err)
	listeners, err := listener.NewService(listener.Options{Store: f.q, Tx: f.tx, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	consumers := &subscriptionConsumers{existing: map[uuid.UUID]bool{}}
	svc, err := webhooksub.NewService(webhooksub.Options{
		Store: f.q, Tx: f.tx, Consumers: consumers, Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	ctx := context.Background()
	acme, other := f.workspace(t, "acme"), f.workspace(t, "other")
	inbound, err := listeners.Create(ctx, acme, listener.CreateInput{DisplayName: "Inbound", ListenerType: "mta", StreamType: "transactional"})
	require.NoError(t, err)
	test, prod, third := f.endpoint(t, acme, "n8n-test"), f.endpoint(t, acme, "n8n-prod"), f.endpoint(t, acme, "third")
	foreign := f.endpoint(t, other, "foreign")

	subscribe := func(endpoint uuid.UUID) (db.WebhookSubscription, error) {
		return svc.Create(ctx, acme, inbound.ID, webhooksub.CreateInput{WebhookEndpointID: endpoint, EventTypes: []string{"*"}})
	}
	_, err = subscribe(foreign)
	require.ErrorIs(t, err, webhooksub.ErrEndpointUnavailable, "another workspace's endpoint")
	first, err := subscribe(test)
	require.NoError(t, err)
	_, err = subscribe(test)
	require.ErrorIs(t, err, webhooksub.ErrAlreadyExists)
	second, err := subscribe(prod)
	require.NoError(t, err, "a second registration does not replace the first")
	_, err = subscribe(third)
	require.ErrorIs(t, err, webhooksub.ErrQuotaExceeded, "the listener's limit is two subscriptions")
	_, err = svc.Get(ctx, other, inbound.ID, first.ID)
	require.ErrorIs(t, err, webhooksub.ErrListenerNotFound, "another workspace cannot see the listener")

	consumers.ensured = nil
	summary, err := svc.ConvergeConsumers(ctx)
	require.NoError(t, err)
	assert.Equal(t, webhooksub.Convergence{Subscriptions: 2, Ensured: 2}, summary)
	assert.ElementsMatch(t, []uuid.UUID{first.ID, second.ID}, consumers.ensured)

	require.NoError(t, listeners.Delete(ctx, acme, inbound.ID))
	consumers.existing = map[uuid.UUID]bool{first.ID: true, second.ID: true}
	summary, err = svc.ConvergeConsumers(ctx)
	require.NoError(t, err)
	assert.Equal(t, webhooksub.Convergence{Pruned: 2}, summary)
	assert.ElementsMatch(t, []uuid.UUID{first.ID, second.ID}, consumers.removed, "a deleted listener's subscriptions lose their consumers")
}
