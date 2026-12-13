// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Delete removes the workspace's relay and schedules its credentials for removal. A relay a
// published routing script still names cannot be deleted.
func (s *Service) Delete(ctx context.Context, t tenant.Tenant, id uuid.UUID) error {
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := q.GetSMTPRelayByTenantForUpdate(ctx, db.GetSMTPRelayByTenantForUpdateParams{
			ID: id, TenantID: t.ID,
		})
		if err != nil {
			return err
		}
		if _, err := q.DeleteSMTPRelayByTenant(ctx, db.DeleteSMTPRelayByTenantParams{
			ID: id, TenantID: t.ID,
		}); err != nil {
			return err
		}
		return cleanupNow(ctx, q, current.VaultPath)
	})
	return deleteError(err)
}

// deleteError maps a failed delete to the relay's domain errors.
func deleteError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case isConstraint(err, constraintReferenced):
		return ErrReferenced
	default:
		return fmt.Errorf("relay: delete: %w", err)
	}
}
