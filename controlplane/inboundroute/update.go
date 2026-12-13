// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package inboundroute

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// UpdateInput is an inbound route's replacement.
type UpdateInput struct {
	ListenerID uuid.UUID
	DomainName string
}

// Update replaces the route's listener and domain. The domain must already be the workspace's; the
// statement itself resets the challenge and the verification state only when the domain changes.
func (s *Service) Update(ctx context.Context, t tenant.Tenant, id uuid.UUID, in UpdateInput) (db.InboundRoute, error) {
	if _, err := s.Get(ctx, t, id); err != nil {
		return db.InboundRoute{}, err
	}
	domainName, err := normalizeDomainName(in.DomainName)
	if err != nil {
		return db.InboundRoute{}, err
	}
	if err := checkListener(ctx, s.store, t.ID, in.ListenerID); err != nil {
		return db.InboundRoute{}, err
	}
	if err := requireDomain(ctx, s.store, t.ID, domainName); err != nil {
		return db.InboundRoute{}, err
	}
	token, err := verificationToken()
	if err != nil {
		return db.InboundRoute{}, err
	}
	updated, err := s.store.UpdateInboundRouteByTenant(ctx, db.UpdateInboundRouteByTenantParams{
		MtaListenerID: in.ListenerID, InboundVerificationToken: token, ID: id, TenantID: t.ID, DomainName: domainName,
	})
	switch {
	case err == nil:
		return updated, nil
	case errors.Is(err, pgx.ErrNoRows):
		return db.InboundRoute{}, ErrNotFound
	case uniqueOn(err, constraintRouteDomainUnique):
		return db.InboundRoute{}, ErrAlreadyExists
	default:
		return db.InboundRoute{}, fmt.Errorf("inboundroute: update: %w", err)
	}
}

// requireDomain requires the workspace to own the domain already.
func requireDomain(ctx context.Context, q domainReader, tenantID uuid.UUID, domainName string) error {
	_, err := q.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: domainName})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrDomainNotFound
	}
	if err != nil {
		return fmt.Errorf("inboundroute: read domain: %w", err)
	}
	return nil
}
