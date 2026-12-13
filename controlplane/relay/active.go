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

// SetActive turns the relay on or off. Turning one on requires credentials it can read, and a relay
// a published routing script still names cannot be turned off.
func (s *Service) SetActive(ctx context.Context, t tenant.Tenant, id uuid.UUID, active bool) (db.SmtpRelay, error) {
	current, err := s.Get(ctx, t, id)
	if err != nil {
		return db.SmtpRelay{}, err
	}
	if active {
		if err := s.requireCredentials(ctx, t, current); err != nil {
			return db.SmtpRelay{}, err
		}
	}
	updated, err := s.store.SetSMTPRelayActiveByTenant(ctx, db.SetSMTPRelayActiveByTenantParams{
		IsActive: &active, ID: id, TenantID: t.ID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return db.SmtpRelay{}, ErrNotFound
	case isConstraint(err, constraintReferenced):
		return db.SmtpRelay{}, ErrReferenced
	case err != nil:
		return db.SmtpRelay{}, fmt.Errorf("relay: set active: %w", err)
	}
	return updated, nil
}

// requireCredentials reports whether the relay's credentials can still be read. It reads them to
// prove they are there and discards them: the credentials are never shown to a caller.
func (s *Service) requireCredentials(ctx context.Context, t tenant.Tenant, relay db.SmtpRelay) error {
	if _, err := s.secrets.GetSMTPRelay(ctx, t.ID, relay.VaultPath); err != nil {
		return fmt.Errorf("relay: read credentials: %w", err)
	}
	return nil
}
