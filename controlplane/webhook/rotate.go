// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/tenant"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// RotateSecret replaces the endpoint's signing secret immediately and returns the new one once. The
// new secret is written under a fresh version path and staged for cleanup, so a failure at any step
// leaves the previous secret in force; the version the endpoint no longer names is queued for
// deletion.
func (s *Service) RotateSecret(ctx context.Context, t tenant.Tenant, id uuid.UUID) (Issued, error) {
	endpoint, err := s.get(ctx, t, id)
	if err != nil {
		return Issued{}, err
	}
	secret, kid, err := generateSigningMaterial()
	if err != nil {
		return Issued{}, fmt.Errorf("webhook: generate signing secret: %w", err)
	}
	path := signingVersionPath(t.ID, endpoint.ID, uuid.New())
	if err := enqueueCleanup(ctx, s.store, path, kindSigningSecret, s.now().Add(stagedSecretCleanupDelay)); err != nil {
		return Issued{}, fmt.Errorf("webhook: stage signing-secret rotation: %w", err)
	}
	secretRef, err := s.secrets.PutWebhookEndpoint(ctx, t.ID, path, secrets.WebhookEndpointSecret{
		SigningSecret: secret, SigningKID: kid,
	})
	if err != nil {
		return Issued{}, fmt.Errorf("webhook: store signing secret: %w", err)
	}
	updated, err := s.swapSecret(ctx, t.ID, endpoint.ID, kid, secretRef, path)
	if err != nil {
		s.discardSecret(ctx, endpoint.ID, secretRef)
		return Issued{}, err
	}
	return Issued{Endpoint: updated, Secret: secret}, nil
}

// swapSecret points the endpoint at the new secret version under its row lock and queues the
// version it replaced for deletion.
func (s *Service) swapSecret(ctx context.Context, tenantID, endpointID uuid.UUID, kid, secretRef, path string) (db.WebhookEndpoint, error) {
	var updated db.WebhookEndpoint
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := q.GetWebhookEndpointByTenantForUpdate(ctx, db.GetWebhookEndpointByTenantForUpdateParams{ID: endpointID, TenantID: tenantID})
		if err != nil {
			return err
		}
		rotated, err := q.RotateWebhookEndpointSecretByTenant(ctx, db.RotateWebhookEndpointSecretByTenantParams{
			SigningKid: kid, VaultPath: secretRef, ID: endpointID, TenantID: tenantID,
		})
		if err != nil {
			return err
		}
		updated = rotated
		if err := q.CancelSecretCleanup(ctx, path); err != nil {
			return err
		}
		return enqueueCleanup(ctx, q, current.VaultPath, kindSigningSecret, s.now())
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.WebhookEndpoint{}, ErrNotFound
	}
	if err != nil {
		return db.WebhookEndpoint{}, fmt.Errorf("webhook: rotate signing secret: %w", err)
	}
	return updated, nil
}
