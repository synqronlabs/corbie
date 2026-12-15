// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package webhooksub is the control plane's webhook subscription resource: which of a workspace's
// webhook endpoints receive a listener's client notification events, and of which types.
//
// Postgres decides which subscriptions exist. Each one has a consumer on the hub's CLIENT_NOTIFY
// that the webhooks service delivers from; the convergence pass creates the consumers that are
// missing and removes the ones whose subscription is gone. Create and Delete also do this for
// their own subscription at once, but only as a shortcut: a failure there is repaired by the next
// pass, and a consumer starts at its subscription's creation time, so it misses no event however
// late it is created, within the stream's retention.
package webhooksub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/bus"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/quota"
	db "corbie.sh/store/postgres/gen"
)

// Store is what the subscription operations read and write outside a transaction. *db.Queries
// implements it.
type Store interface {
	GetListenerByTenant(ctx context.Context, arg db.GetListenerByTenantParams) (db.Listener, error)
	GetWebhookSubscriptionByListener(ctx context.Context, arg db.GetWebhookSubscriptionByListenerParams) (db.WebhookSubscription, error)
	ListWebhookSubscriptionsByListener(ctx context.Context, arg db.ListWebhookSubscriptionsByListenerParams) ([]db.WebhookSubscription, error)
	UpdateWebhookSubscriptionEventTypes(ctx context.Context, arg db.UpdateWebhookSubscriptionEventTypesParams) (db.WebhookSubscription, error)
	DeleteWebhookSubscriptionByListener(ctx context.Context, arg db.DeleteWebhookSubscriptionByListenerParams) (int64, error)
	ListWebhookSubscriptionConsumers(ctx context.Context, arg db.ListWebhookSubscriptionConsumersParams) ([]db.ListWebhookSubscriptionConsumersRow, error)
	ListExistingWebhookSubscriptionIDs(ctx context.Context, ids []uuid.UUID) ([]uuid.UUID, error)
}

// Consumers manages the subscriptions' consumers on the hub. *bus.NotificationConsumers
// implements it.
type Consumers interface {
	EnsureSubscriptionConsumer(ctx context.Context, sub bus.SubscriptionConsumer) error
	DeleteSubscriptionConsumer(ctx context.Context, subscriptionID uuid.UUID) error
	// SubscriptionConsumers returns the consumers that exist, keyed by subscription, each true
	// when its settings are current.
	SubscriptionConsumers(ctx context.Context) (map[uuid.UUID]bool, error)
}

// Options are what a Service is built from. Store, Tx, and Logger are required. Without Consumers
// the subscriptions are stored but no consumer is created, and the convergence pass refuses to
// run.
type Options struct {
	Store     Store
	Tx        api.TxRunner
	Consumers Consumers
	Logger    *slog.Logger
}

// Service holds the webhook subscription operations.
type Service struct {
	store     Store
	tx        api.TxRunner
	consumers Consumers
	logger    *slog.Logger
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil || opts.Logger == nil {
		return nil, errors.New("webhooksub: store, transactions, and logger are required")
	}
	return &Service{store: opts.Store, tx: opts.Tx, consumers: opts.Consumers, logger: opts.Logger}, nil
}

// CreateInput is a new subscription.
type CreateInput struct {
	WebhookEndpointID uuid.UUID
	EventTypes        []string
}

// Create subscribes one of the workspace's active endpoints to a listener's events. The listener
// is locked so two requests cannot both pass its quota. The endpoint is checked here and again by
// the database, whose foreign key and trigger refuse another workspace's endpoint or an inactive
// one whatever this check found.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID, in CreateInput) (db.WebhookSubscription, error) {
	eventTypes, err := normalizeEventTypes(in.EventTypes)
	if err != nil {
		return db.WebhookSubscription{}, err
	}
	var row db.WebhookSubscription
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		if err := lockListener(ctx, q, t, listenerID); err != nil {
			return err
		}
		if err := checkEndpoint(ctx, q, t, in.WebhookEndpointID); err != nil {
			return err
		}
		if err := checkQuota(ctx, q, t.ID, listenerID); err != nil {
			return err
		}
		row, err = q.CreateWebhookSubscription(ctx, db.CreateWebhookSubscriptionParams{
			TenantID: t.ID, ListenerID: listenerID, WebhookEndpointID: in.WebhookEndpointID, EventTypes: eventTypes,
		})
		return mapWriteError(err)
	})
	if err != nil {
		return db.WebhookSubscription{}, err
	}
	s.ensureConsumer(ctx, row)
	return row, nil
}

// Get returns one of a listener's subscriptions.
func (s *Service) Get(ctx context.Context, t tenant.Tenant, listenerID, id uuid.UUID) (db.WebhookSubscription, error) {
	if err := s.resolveListener(ctx, t, listenerID); err != nil {
		return db.WebhookSubscription{}, err
	}
	row, err := s.store.GetWebhookSubscriptionByListener(ctx, db.GetWebhookSubscriptionByListenerParams{
		ID: id, ListenerID: listenerID, TenantID: t.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.WebhookSubscription{}, ErrNotFound
	}
	if err != nil {
		return db.WebhookSubscription{}, fmt.Errorf("webhooksub: read: %w", err)
	}
	return row, nil
}

// List returns one page of a listener's subscriptions in ID order, page.Limit rows, for
// api.Paginate; the cursor is the subscription's ID.
func (s *Service) List(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID, page api.Page) ([]db.WebhookSubscription, error) {
	if err := s.resolveListener(ctx, t, listenerID); err != nil {
		return nil, err
	}
	params := db.ListWebhookSubscriptionsByListenerParams{ListenerID: listenerID, TenantID: t.ID, Limit: page.Limit()}
	if page.HasCursor() {
		afterID, err := uuid.Parse(page.Cursor[0])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterID = true, afterID
	}
	rows, err := s.store.ListWebhookSubscriptionsByListener(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("webhooksub: list: %w", err)
	}
	return rows, nil
}

// Replace changes which event types a subscription delivers. Its consumer reads every event of
// the listener, so nothing changes in NATS: the webhooks service reads the new selection on its
// next refresh.
func (s *Service) Replace(ctx context.Context, t tenant.Tenant, listenerID, id uuid.UUID, selected []string) (db.WebhookSubscription, error) {
	eventTypes, err := normalizeEventTypes(selected)
	if err != nil {
		return db.WebhookSubscription{}, err
	}
	if err := s.resolveListener(ctx, t, listenerID); err != nil {
		return db.WebhookSubscription{}, err
	}
	row, err := s.store.UpdateWebhookSubscriptionEventTypes(ctx, db.UpdateWebhookSubscriptionEventTypesParams{
		EventTypes: eventTypes, ID: id, ListenerID: listenerID, TenantID: t.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.WebhookSubscription{}, ErrNotFound
	}
	if err != nil {
		return db.WebhookSubscription{}, fmt.Errorf("webhooksub: update event types: %w", err)
	}
	return row, nil
}

// Delete removes a subscription and then its consumer. A consumer left by a failed removal reads
// events no one delivers until the next convergence pass removes it.
func (s *Service) Delete(ctx context.Context, t tenant.Tenant, listenerID, id uuid.UUID) error {
	if err := s.resolveListener(ctx, t, listenerID); err != nil {
		return err
	}
	deleted, err := s.store.DeleteWebhookSubscriptionByListener(ctx, db.DeleteWebhookSubscriptionByListenerParams{
		ID: id, ListenerID: listenerID, TenantID: t.ID,
	})
	if err != nil {
		return fmt.Errorf("webhooksub: delete: %w", err)
	}
	if deleted == 0 {
		return ErrNotFound
	}
	if s.consumers != nil {
		if err := s.consumers.DeleteSubscriptionConsumer(ctx, id); err != nil {
			s.logger.WarnContext(ctx, "delete webhook subscription consumer failed; the convergence pass will retry", "subscription_id", id, "err", err)
		}
	}
	return nil
}

// ensureConsumer creates a new subscription's consumer at once, so delivery starts without
// waiting for the convergence pass, which repairs a failure here.
func (s *Service) ensureConsumer(ctx context.Context, row db.WebhookSubscription) {
	if s.consumers == nil {
		return
	}
	err := s.consumers.EnsureSubscriptionConsumer(ctx, bus.SubscriptionConsumer{
		ID: row.ID, TenantID: row.TenantID, ListenerID: row.ListenerID, CreatedAt: row.CreatedAt,
	})
	if err != nil {
		s.logger.WarnContext(ctx, "create webhook subscription consumer failed; the convergence pass will retry", "subscription_id", row.ID, "err", err)
	}
}

// resolveListener refuses a listener the workspace does not have.
func (s *Service) resolveListener(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID) error {
	_, err := s.store.GetListenerByTenant(ctx, db.GetListenerByTenantParams{ID: listenerID, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrListenerNotFound
	}
	if err != nil {
		return fmt.Errorf("webhooksub: read listener: %w", err)
	}
	return nil
}

// lockListener holds the workspace's listener for the rest of the transaction.
func lockListener(ctx context.Context, q db.Querier, t tenant.Tenant, listenerID uuid.UUID) error {
	_, err := q.LockListenerForWebhookSubscriptionCreate(ctx, db.LockListenerForWebhookSubscriptionCreateParams{
		ListenerID: listenerID, TenantID: t.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrListenerNotFound
	}
	if err != nil {
		return fmt.Errorf("webhooksub: lock listener: %w", err)
	}
	return nil
}

// checkEndpoint refuses an endpoint the workspace does not have or has deactivated.
func checkEndpoint(ctx context.Context, q db.Querier, t tenant.Tenant, endpointID uuid.UUID) error {
	endpoint, err := q.GetWebhookEndpointByTenant(ctx, db.GetWebhookEndpointByTenantParams{ID: endpointID, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrEndpointUnavailable
	}
	if err != nil {
		return fmt.Errorf("webhooksub: read webhook endpoint: %w", err)
	}
	if !endpoint.IsActive {
		return ErrEndpointUnavailable
	}
	return nil
}

// checkQuota refuses a subscription that would pass the listener's limit.
func checkQuota(ctx context.Context, q db.Querier, tenantID, listenerID uuid.UUID) error {
	enforcer, err := quota.New(q)
	if err != nil {
		return fmt.Errorf("webhooksub: build quota enforcer: %w", err)
	}
	if err := enforcer.CheckWebhookSubscriptionCreate(ctx, tenantID, listenerID); err != nil {
		if quota.IsExceeded(err) {
			return ErrQuotaExceeded
		}
		return fmt.Errorf("webhooksub: check quota: %w", err)
	}
	return nil
}

// The constraints the database refuses a subscription with.
const (
	constraintListenerEndpoint    = "webhook_subscriptions_listener_endpoint_key"
	constraintEndpointForeignKey  = "webhook_subscriptions_endpoint_fkey"
	constraintEndpointUnavailable = "webhook_subscription_endpoint_unavailable"
)

// mapWriteError turns the database's refusals into the resource's errors.
func mapWriteError(err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.ConstraintName {
		case constraintListenerEndpoint:
			return ErrAlreadyExists
		case constraintEndpointForeignKey, constraintEndpointUnavailable:
			return ErrEndpointUnavailable
		}
	}
	return fmt.Errorf("webhooksub: create: %w", err)
}
