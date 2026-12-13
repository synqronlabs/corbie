// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package inboundroute is the control plane's inbound-route resource: the domains a workspace
// receives mail for, the MTA listener each one arrives at, and the DNS verification state the
// scheduler maintains for them (core/ARCHITECTURE.md, "Control plane").
package inboundroute

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/dns"
	db "corbie.sh/store/postgres/gen"
)

// tenantLocker serialises writes that share a workspace's quota.
type tenantLocker interface {
	LockTenantForInboundRouteCreate(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
}

// listenerReader reads a workspace's listener.
type listenerReader interface {
	GetListenerByTenant(ctx context.Context, arg db.GetListenerByTenantParams) (db.Listener, error)
}

// domainReader reads a workspace's domain by name.
type domainReader interface {
	GetDomainByName(ctx context.Context, arg db.GetDomainByNameParams) (db.Domain, error)
}

// Store is what the inbound-route operations read and write. *db.Queries implements it.
type Store interface {
	GetInboundRouteByTenant(ctx context.Context, arg db.GetInboundRouteByTenantParams) (db.InboundRoute, error)
	ListInboundRoutesByTenant(ctx context.Context, arg db.ListInboundRoutesByTenantParams) ([]db.InboundRoute, error)
	ListFilteredInboundRoutesByTenant(ctx context.Context, arg db.ListFilteredInboundRoutesByTenantParams) ([]db.InboundRoute, error)
	UpdateInboundRouteByTenant(ctx context.Context, arg db.UpdateInboundRouteByTenantParams) (db.InboundRoute, error)
	DeleteInboundRouteByTenant(ctx context.Context, arg db.DeleteInboundRouteByTenantParams) (db.InboundRoute, error)
	GetListenerByTenant(ctx context.Context, arg db.GetListenerByTenantParams) (db.Listener, error)
	GetDomainByName(ctx context.Context, arg db.GetDomainByNameParams) (db.Domain, error)
}

// Options are what a Service is built from. Every field is required: the inbound host is the MX
// target the API tells a workspace to publish.
type Options struct {
	Store     Store
	Tx        api.TxRunner
	DNSConfig dns.DomainDNSConfig
}

// Service holds the inbound-route operations.
type Service struct {
	store     Store
	tx        api.TxRunner
	dnsConfig dns.DomainDNSConfig
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil {
		return nil, errors.New("inboundroute: store and transactions are required")
	}
	if opts.DNSConfig.InboundSMTPHostname == "" {
		return nil, errors.New("inboundroute: the inbound SMTP hostname is required")
	}
	return &Service{store: opts.Store, tx: opts.Tx, dnsConfig: opts.DNSConfig}, nil
}

// Get returns the workspace's inbound route.
func (s *Service) Get(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.InboundRoute, error) {
	route, err := s.store.GetInboundRouteByTenant(ctx, db.GetInboundRouteByTenantParams{ID: id, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.InboundRoute{}, ErrNotFound
	}
	if err != nil {
		return db.InboundRoute{}, fmt.Errorf("inboundroute: read: %w", err)
	}
	return route, nil
}

// Delete removes the workspace's inbound route.
func (s *Service) Delete(ctx context.Context, t tenant.Tenant, id uuid.UUID) error {
	_, err := s.store.DeleteInboundRouteByTenant(ctx, db.DeleteInboundRouteByTenantParams{ID: id, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("inboundroute: delete: %w", err)
	}
	return nil
}

// verificationToken is a random token that names a route's tenant-bound TXT challenge. The
// scheduler verifies the same value, "corbie-inbound=" followed by the token, at the record's name.
func verificationToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("%w: %w", ErrTokenFailed, err)
	}
	return "inb-v" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw[:])), nil
}
