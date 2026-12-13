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
	db "corbie.sh/store/postgres/gen"
)

// Delete removes the endpoint and queues its signing secret and credential for deletion from
// OpenBao. A referenced endpoint is refused, and the reference trigger refuses one that a routing
// script is published against between the check and the delete.
func (s *Service) Delete(ctx context.Context, t tenant.Tenant, id uuid.UUID) error {
	endpoint, err := s.get(ctx, t, id)
	if err != nil {
		return err
	}
	if err := s.checkUnreferenced(ctx, t.ID, endpoint.WebhookRef); err != nil {
		return err
	}
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := q.GetWebhookEndpointByTenantForUpdate(ctx, db.GetWebhookEndpointByTenantForUpdateParams{ID: id, TenantID: t.ID})
		if err != nil {
			return err
		}
		if _, err := q.DeleteWebhookEndpointByTenant(ctx, db.DeleteWebhookEndpointByTenantParams{ID: id, TenantID: t.ID}); err != nil {
			return err
		}
		if current.CredentialVaultPath != nil {
			if err := enqueueCleanup(ctx, q, *current.CredentialVaultPath, kindCredential, s.now()); err != nil {
				return err
			}
		}
		return enqueueCleanup(ctx, q, current.VaultPath, kindSigningSecret, s.now())
	})
	switch {
	case isReferenced(err):
		return ErrReferenced
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return fmt.Errorf("webhook: delete: %w", err)
	}
	return nil
}
