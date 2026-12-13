// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package forwarding

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Delete removes the workspace's destination. A destination a published routing script still names
// cannot be deleted, and the schema says so.
func (s *Service) Delete(ctx context.Context, t tenant.Tenant, id uuid.UUID) error {
	_, err := s.store.DeleteSMTPForwardDestinationByTenant(ctx, db.DeleteSMTPForwardDestinationByTenantParams{ID: id, TenantID: t.ID})
	switch {
	case isConstraint(err, constraintReferenced):
		return ErrReferenced
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return fmt.Errorf("forwarding: delete: %w", err)
	}
	return nil
}
