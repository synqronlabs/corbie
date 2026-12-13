// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Update replaces the endpoint's display name and target URL. A referenced endpoint may still be
// updated: only deactivation and deletion are refused while a routing script names it.
func (s *Service) Update(ctx context.Context, t tenant.Tenant, id uuid.UUID, in UpdateInput) (db.WebhookEndpoint, error) {
	displayName, err := api.DisplayName(in.DisplayName)
	if err != nil {
		return db.WebhookEndpoint{}, err
	}
	targetURL, err := s.normalizeTargetURL(ctx, in.TargetURL)
	if err != nil {
		return db.WebhookEndpoint{}, err
	}
	row, err := s.store.UpdateWebhookEndpointByTenant(ctx, db.UpdateWebhookEndpointByTenantParams{
		DisplayName: displayName, TargetUrl: targetURL, ID: id, TenantID: t.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.WebhookEndpoint{}, ErrNotFound
	}
	if err != nil {
		return db.WebhookEndpoint{}, fmt.Errorf("webhook: update: %w", err)
	}
	return row, nil
}

// SetActive activates or deactivates the endpoint. Deactivation is refused while a published
// routing script still names it, so a script cannot lose its destination mid-run.
func (s *Service) SetActive(ctx context.Context, t tenant.Tenant, id uuid.UUID, active bool) (db.WebhookEndpoint, error) {
	endpoint, err := s.get(ctx, t, id)
	if err != nil {
		return db.WebhookEndpoint{}, err
	}
	if !active {
		if err := s.checkUnreferenced(ctx, t.ID, endpoint.WebhookRef); err != nil {
			return db.WebhookEndpoint{}, err
		}
	}
	row, err := s.store.SetWebhookEndpointActiveByTenant(ctx, db.SetWebhookEndpointActiveByTenantParams{
		IsActive: active, ID: id, TenantID: t.ID,
	})
	switch {
	case isReferenced(err):
		return db.WebhookEndpoint{}, ErrReferenced
	case errors.Is(err, pgx.ErrNoRows):
		return db.WebhookEndpoint{}, ErrNotFound
	case err != nil:
		return db.WebhookEndpoint{}, fmt.Errorf("webhook: set active: %w", err)
	}
	return row, nil
}
