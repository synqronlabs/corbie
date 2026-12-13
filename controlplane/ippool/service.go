// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ippool

import (
	"context"
	"errors"
	"net/netip"

	"uuid"

	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

// Store is what the pool, address, and lease operations read and write outside a transaction.
// *db.Queries implements it.
type Store interface {
	CreateIPPool(ctx context.Context, arg db.CreateIPPoolParams) (db.IpPool, error)
	GetIPPool(ctx context.Context, id uuid.UUID) (db.IpPool, error)
	ListIPPools(ctx context.Context, arg db.ListIPPoolsParams) ([]db.IpPool, error)
	ReconcileIPPool(ctx context.Context, arg db.ReconcileIPPoolParams) (db.IpPool, error)
	DeleteIPPool(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	ListDedicatedIPLeasesByPool(ctx context.Context, poolID uuid.UUID) ([]db.DedicatedIpLease, error)

	GetIPAddressByAddress(ctx context.Context, ipAddress netip.Addr) (db.IpAddress, error)
	GetIPAddressByPool(ctx context.Context, arg db.GetIPAddressByPoolParams) (db.IpAddress, error)
	ListIPAddressesByPool(ctx context.Context, arg db.ListIPAddressesByPoolParams) ([]db.IpAddress, error)
	ListIPAddressesByAgent(ctx context.Context, agentID *uuid.UUID) ([]db.IpAddress, error)
	ListUnassignedIPAddresses(ctx context.Context) ([]db.IpAddress, error)
	UpdateIPAddressStatus(ctx context.Context, arg db.UpdateIPAddressStatusParams) (db.IpAddress, error)
	ClearIPAddressPool(ctx context.Context, arg db.ClearIPAddressPoolParams) (db.IpAddress, error)
	DeleteIPAddress(ctx context.Context, id uuid.UUID) (uuid.UUID, error)

	ListEdgeAgents(ctx context.Context, arg db.ListEdgeAgentsParams) ([]db.EdgeAgent, error)
	ListActiveEdgeAgents(ctx context.Context) ([]db.EdgeAgent, error)
	ListAllGlobalSuppressions(ctx context.Context) ([]db.ListAllGlobalSuppressionsRow, error)
	ListAllTenantSuppressions(ctx context.Context) ([]db.ListAllTenantSuppressionsRow, error)

	GetTenantBySlug(ctx context.Context, slug string) (db.Tenant, error)
	LockTenantForDedicatedIPLeaseCreate(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	DeriveDedicatedIPLeaseRef(ctx context.Context, arg db.DeriveDedicatedIPLeaseRefParams) (string, error)
	CreateDedicatedIPLease(ctx context.Context, arg db.CreateDedicatedIPLeaseParams) (db.DedicatedIpLease, error)
	GetDedicatedIPLease(ctx context.Context, arg db.GetDedicatedIPLeaseParams) (db.DedicatedIpLease, error)
	ListDedicatedIPLeases(ctx context.Context, arg db.ListDedicatedIPLeasesParams) ([]db.ListDedicatedIPLeasesRow, error)
	ListDedicatedIPPoolsByTenant(ctx context.Context, arg db.ListDedicatedIPPoolsByTenantParams) ([]db.ListDedicatedIPPoolsByTenantRow, error)
	DeleteDedicatedIPLease(ctx context.Context, arg db.DeleteDedicatedIPLeaseParams) (db.DedicatedIpLease, error)
}

// Options are what a Service is built from. Both are required.
type Options struct {
	Store Store
	Tx    api.TxRunner
}

// Service holds the pool, address, and dedicated-lease operations.
type Service struct {
	store Store
	tx    api.TxRunner
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil {
		return nil, errors.New("ippool: store and transactions are required")
	}
	return &Service{store: opts.Store, tx: opts.Tx}, nil
}

// Lease is a workspace's dedicated pool as the platform API shows it.
type Lease struct {
	TenantID   uuid.UUID
	TenantSlug string
	PoolID     uuid.UUID
	Ref        string
}

// uniqueOn reports whether err violates the named unique constraint.
func uniqueOn(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return api.IsUniqueViolation(err) && errors.As(err, &pgErr) && pgErr.ConstraintName == constraint
}

// constraintOn reports whether err is a Postgres error carrying the named constraint, including the
// triggers that raise an integrity error with a constraint name of their own.
func constraintOn(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == constraint
}
