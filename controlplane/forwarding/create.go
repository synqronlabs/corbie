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

// Create adds a pending forward destination to the workspace and, when mail can be sent, queues its
// ownership-verification message in the same transaction. A destination that cannot be verified is
// not created at all.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, in CreateInput) (Destination, error) {
	in, err := normalizeCreate(in)
	if err != nil {
		return Destination{}, err
	}
	var created db.SmtpForwardDestination
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		if err := lockTenant(ctx, q, t.ID); err != nil {
			return err
		}
		_, err := q.GetSMTPForwardDestinationByRef(ctx, db.GetSMTPForwardDestinationByRefParams{TenantID: t.ID, DestinationRef: in.DestinationRef})
		switch {
		case err == nil:
			return ErrAlreadyExists
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("forwarding: check for an existing destination: %w", err)
		}
		created, err = q.CreateSMTPForwardDestination(ctx, db.CreateSMTPForwardDestinationParams{
			TenantID: t.ID, DestinationRef: in.DestinationRef, DisplayName: in.DisplayName, EmailAddress: in.EmailAddress,
		})
		if err != nil {
			switch {
			case isConstraint(err, constraintRefUnique):
				return ErrAlreadyExists
			case isConstraint(err, constraintAddressUnique):
				return ErrAddressExists
			default:
				return fmt.Errorf("forwarding: insert: %w", err)
			}
		}
		if !s.mailEnabled {
			return nil
		}
		if err := s.checkLimit(ctx, q, t.ID); err != nil {
			return err
		}
		return s.enqueue(ctx, q, t, created, "forwarding_destination_verification:"+created.ID.String())
	})
	if err != nil {
		return Destination{}, err
	}
	return s.withDelivery(ctx, fromRow(created))
}

// lockTenant holds the workspace so two creates cannot both pass the same check or the same mail
// limit.
func lockTenant(ctx context.Context, q db.Querier, tenantID uuid.UUID) error {
	_, err := q.LockTenantForSMTPForwardDestinationCreate(ctx, tenantID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return tenant.ErrNotFound
	case err != nil:
		return fmt.Errorf("forwarding: lock workspace: %w", err)
	}
	return nil
}
