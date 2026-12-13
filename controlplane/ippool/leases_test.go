// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ippool

import (
	"context"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

func TestCreateLeaseLeasesAProvisioningPool(t *testing.T) {
	tenantID, poolID := uuid.New(), uuid.New()
	store := &fakeStore{
		tenant:     db.Tenant{ID: tenantID, Slug: "acme"},
		pool:       db.IpPool{ID: poolID, Status: poolStatusProvisioning},
		derivedRef: "acme-pool",
	}
	svc := newService(t, store)

	lease, err := svc.CreateLease(context.Background(), LeaseInput{TenantSlug: "acme", PoolID: poolID})
	require.NoError(t, err)
	require.NotNil(t, store.createdLease)
	assert.Equal(t, tenantID, store.createdLease.TenantID)
	assert.Equal(t, poolID, store.createdLease.PoolID)
	assert.Equal(t, "acme-pool", store.createdLease.Ref)
	assert.Equal(t, Lease{TenantID: tenantID, TenantSlug: "acme", PoolID: poolID, Ref: "acme-pool"}, lease)
}

func TestCreateLeaseRequiresAProvisioningPool(t *testing.T) {
	store := &fakeStore{
		tenant: db.Tenant{ID: uuid.New(), Slug: "acme"},
		pool:   db.IpPool{Status: poolStatusActive},
	}
	svc := newService(t, store)
	_, err := svc.CreateLease(context.Background(), LeaseInput{TenantSlug: "acme", PoolID: uuid.New()})
	require.ErrorIs(t, err, ErrLeasePoolNotProvisioning)
}

func TestCreateLeaseRequiresTheWorkspaceAndPool(t *testing.T) {
	svc := newService(t, &fakeStore{tenantErr: pgx.ErrNoRows})
	_, err := svc.CreateLease(context.Background(), LeaseInput{TenantSlug: "acme", PoolID: uuid.New()})
	require.ErrorIs(t, err, ErrLeaseTargetNotFound)

	svc = newService(t, &fakeStore{tenant: db.Tenant{ID: uuid.New()}, poolErr: pgx.ErrNoRows})
	_, err = svc.CreateLease(context.Background(), LeaseInput{TenantSlug: "acme", PoolID: uuid.New()})
	require.ErrorIs(t, err, ErrLeaseTargetNotFound)
}

func TestCreateLeaseMapsItsConflicts(t *testing.T) {
	base := &fakeStore{tenant: db.Tenant{ID: uuid.New()}, pool: db.IpPool{Status: poolStatusProvisioning}}
	base.createLeaseErr = uniqueViolation(constraintLeaseRef)
	svc := newService(t, base)
	_, err := svc.CreateLease(context.Background(), LeaseInput{TenantSlug: "acme", PoolID: uuid.New(), Ref: "pool"})
	require.ErrorIs(t, err, ErrLeaseRefTaken)

	base.createLeaseErr = uniqueViolation(constraintLeasePool)
	svc = newService(t, base)
	_, err = svc.CreateLease(context.Background(), LeaseInput{TenantSlug: "acme", PoolID: uuid.New(), Ref: "pool"})
	require.ErrorIs(t, err, ErrLeasePoolAssigned)
}

func TestCreateLeaseChargesTheDedicatedQuota(t *testing.T) {
	store := &fakeStore{
		tenant: db.Tenant{ID: uuid.New()},
		pool:   db.IpPool{Status: poolStatusProvisioning},
		quotas: db.GetEffectiveTenantQuotasRow{MaxDedicatedIpLeases: 1, MaxDedicatedIpAddresses: -1},
		usage:  db.GetTenantQuotaUsageRow{DedicatedIpLeases: 1},
	}
	svc := newService(t, store)
	_, err := svc.CreateLease(context.Background(), LeaseInput{TenantSlug: "acme", PoolID: uuid.New()})
	require.ErrorIs(t, err, ErrQuotaExceeded)
}

func TestCreateLeaseChargesTheAddressesThePoolHolds(t *testing.T) {
	store := &fakeStore{
		tenant: db.Tenant{ID: uuid.New()},
		pool:   db.IpPool{Status: poolStatusProvisioning},
		quotas: db.GetEffectiveTenantQuotasRow{MaxDedicatedIpLeases: -1, MaxDedicatedIpAddresses: 2},
		usage:  db.GetTenantQuotaUsageRow{DedicatedIpAddresses: 1},
		count:  2,
	}
	svc := newService(t, store)
	_, err := svc.CreateLease(context.Background(), LeaseInput{TenantSlug: "acme", PoolID: uuid.New()})
	require.ErrorIs(t, err, ErrQuotaExceeded)
}

func TestGetLeaseVerifiesTheWorkspaceAndPool(t *testing.T) {
	tenantID, poolID := uuid.New(), uuid.New()
	store := &fakeStore{
		tenant: db.Tenant{ID: tenantID, Slug: "acme"},
		lease:  db.DedicatedIpLease{TenantID: tenantID, PoolID: poolID, Ref: "pool"},
	}
	svc := newService(t, store)
	lease, err := svc.GetLease(context.Background(), "acme", poolID)
	require.NoError(t, err)
	assert.Equal(t, "pool", lease.Ref)
	assert.Equal(t, "acme", lease.TenantSlug)

	store.getLeaseErr = pgx.ErrNoRows
	_, err = svc.GetLease(context.Background(), "acme", poolID)
	require.ErrorIs(t, err, ErrLeaseNotFound, "a lease of another workspace is not found")

	svc = newService(t, &fakeStore{tenantErr: pgx.ErrNoRows})
	_, err = svc.GetLease(context.Background(), "other", poolID)
	require.ErrorIs(t, err, ErrLeaseNotFound)
}

func TestDeleteLeaseNeedsADrainedPool(t *testing.T) {
	tenantID, poolID := uuid.New(), uuid.New()
	store := &fakeStore{
		tenant: db.Tenant{ID: tenantID, Slug: "acme"},
		lease:  db.DedicatedIpLease{TenantID: tenantID, PoolID: poolID, Ref: "pool"},
	}
	svc := newService(t, store)
	require.NoError(t, svc.DeleteLease(context.Background(), "acme", poolID))

	store.deleteLeaseErr = pgx.ErrNoRows
	require.ErrorIs(t, svc.DeleteLease(context.Background(), "acme", poolID), ErrLeaseDeleteConflict)

	store.deleteLeaseErr = checkViolation(constraintDedicatedPoolReferenced)
	require.ErrorIs(t, svc.DeleteLease(context.Background(), "acme", poolID), ErrLeaseDeleteConflict)
}

func TestListLeasesPassesTheCursor(t *testing.T) {
	store := &fakeStore{}
	svc := newService(t, store)
	page, err := api.ParsePage(10, "", leasePageKey, 2, false)
	require.NoError(t, err)
	poolID := uuid.New()
	page.Cursor = []string{"acme", poolID.String()}
	_, err = svc.ListLeases(context.Background(), page)
	require.NoError(t, err)
	require.NotNil(t, store.leaseListParams)
	assert.True(t, store.leaseListParams.HasCursor)
	assert.Equal(t, "acme", store.leaseListParams.AfterTenantSlug)
	assert.Equal(t, poolID, store.leaseListParams.AfterPoolID)
}
