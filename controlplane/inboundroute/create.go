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
	"corbie.sh/mail/mailfacts"
	"corbie.sh/quota"
	db "corbie.sh/store/postgres/gen"
)

// createQueries is what adding a route needs inside the workspace's transaction. *db.Queries
// implements it.
type createQueries interface {
	tenantLocker
	listenerReader
	domainReader
	CreateInboundOnlyDomain(ctx context.Context, arg db.CreateInboundOnlyDomainParams) (db.Domain, error)
	CreateInboundRoute(ctx context.Context, arg db.CreateInboundRouteParams) (db.InboundRoute, error)
	quota.Queries
}

// CreateInput is an inbound route to create.
type CreateInput struct {
	ListenerID uuid.UUID
	DomainName string
	// OnboardDomainIfMissing onboards an unclaimed inbound-only domain for the workspace first.
	OnboardDomainIfMissing bool
}

// Create adds an inbound route for the workspace. The route must name an MTA listener and a domain
// the workspace owns; when the caller asked, an unclaimed inbound-only domain is onboarded first.
// The workspace is locked so two requests cannot both pass the same quota.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, in CreateInput) (db.InboundRoute, error) {
	domainName, err := normalizeDomainName(in.DomainName)
	if err != nil {
		return db.InboundRoute{}, err
	}
	var route db.InboundRoute
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		var txErr error
		route, txErr = create(ctx, q, t.ID, in, domainName)
		return txErr
	})
	if err != nil {
		return db.InboundRoute{}, err
	}
	return route, nil
}

// create is Create inside the workspace's transaction.
func create(ctx context.Context, q createQueries, tenantID uuid.UUID, in CreateInput, domainName string) (db.InboundRoute, error) {
	if _, err := q.LockTenantForInboundRouteCreate(ctx, tenantID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.InboundRoute{}, tenant.ErrNotFound
		}
		return db.InboundRoute{}, fmt.Errorf("inboundroute: lock workspace: %w", err)
	}
	if err := checkListener(ctx, q, tenantID, in.ListenerID); err != nil {
		return db.InboundRoute{}, err
	}
	if err := claimDomain(ctx, q, tenantID, domainName, in.OnboardDomainIfMissing); err != nil {
		return db.InboundRoute{}, err
	}
	if err := checkQuota(ctx, q, tenantID, quotaInboundRoutes); err != nil {
		return db.InboundRoute{}, err
	}
	return insertRoute(ctx, q, tenantID, in.ListenerID, domainName)
}

// checkListener reports whether the listener is the workspace's and receives inbound mail.
func checkListener(ctx context.Context, q listenerReader, tenantID, listenerID uuid.UUID) error {
	listener, err := q.GetListenerByTenant(ctx, db.GetListenerByTenantParams{ID: listenerID, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrListenerNotFound
	}
	if err != nil {
		return fmt.Errorf("inboundroute: read listener: %w", err)
	}
	if listener.ListenerType != mailfacts.ListenerMTA {
		return ErrNotMTAListener
	}
	return nil
}

// claimDomain requires the workspace to own the domain, onboarding an inbound-only one when the
// caller allows it and the name is unclaimed.
func claimDomain(ctx context.Context, q createQueries, tenantID uuid.UUID, domainName string, onboard bool) error {
	_, err := q.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: domainName})
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("inboundroute: read domain: %w", err)
	case !onboard:
		return ErrDomainNotFound
	}
	if err := checkQuota(ctx, q, tenantID, quotaDomains); err != nil {
		return err
	}
	return onboardDomain(ctx, q, tenantID, domainName)
}

// onboardDomain creates an inbound-only domain, which never enables sending or publishes records.
func onboardDomain(ctx context.Context, q createQueries, tenantID uuid.UUID, domainName string) error {
	token, err := verificationToken()
	if err != nil {
		return err
	}
	_, err = q.CreateInboundOnlyDomain(ctx, db.CreateInboundOnlyDomainParams{
		TenantID: tenantID, DomainName: domainName, VerificationToken: token,
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		// The insert requires an active workspace; this one closed after it was resolved.
		return tenant.ErrClosed
	case uniqueOn(err, constraintDomainGloballyUnique):
		return ErrDomainAlreadyClaimed
	default:
		return fmt.Errorf("inboundroute: onboard domain: %w", err)
	}
}

// insertRoute creates the route with a fresh verification token.
func insertRoute(ctx context.Context, q createQueries, tenantID, listenerID uuid.UUID, domainName string) (db.InboundRoute, error) {
	token, err := verificationToken()
	if err != nil {
		return db.InboundRoute{}, err
	}
	route, err := q.CreateInboundRoute(ctx, db.CreateInboundRouteParams{
		TenantID: tenantID, MtaListenerID: listenerID, DomainName: domainName,
		InboundVerificationToken: token,
	})
	switch {
	case err == nil:
		return route, nil
	case uniqueOn(err, constraintRouteDomainUnique):
		return db.InboundRoute{}, ErrAlreadyExists
	default:
		return db.InboundRoute{}, fmt.Errorf("inboundroute: insert: %w", err)
	}
}
