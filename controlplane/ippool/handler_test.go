// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ippool

import (
	"context"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api/gen"
	db "corbie.sh/store/postgres/gen"
)

func TestGetIPPoolNotFoundMapsTo404(t *testing.T) {
	handler := NewHandler(newService(t, &fakeStore{poolErr: pgx.ErrNoRows}), nil, newErrors(t))
	res, err := handler.GetIPPool(context.Background(), gen.GetIPPoolParams{PoolID: uuid.New()})
	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "ip_pool_not_found", notFound.Response.Code)
	assert.Equal(t, 404, notFound.Response.Status)
}

func TestCreateIPPoolReturns201WithLocation(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{pool: db.IpPool{ID: poolID, Name: "pool-a", StreamType: streamTypeTransactional, Status: poolStatusProvisioning, Weight: 100}}
	handler := NewHandler(newService(t, store), nil, newErrors(t))

	res, err := handler.CreateIPPool(context.Background(), &gen.CreateIPPoolRequest{
		Name: "pool-a", StreamType: gen.IPPoolStreamTypeTransactional,
	})
	require.NoError(t, err)
	created, ok := res.(*gen.IPPoolHeaders)
	require.True(t, ok, "got %T", res)
	location, _ := created.Location.Get()
	assert.Equal(t, "/v1/platform/ip-pools/"+poolID.String(), location)
	assert.False(t, created.Response.Dedicated, "a pool is dedicated only when leased")
	assert.Equal(t, gen.IPPoolWeight(100), created.Response.Weight)
	assert.Nil(t, created.Response.WarmupSteps)
	assert.NoError(t, created.Response.Validate())
}

// The server validates every response against the contract, so a new address must be a valid
// response: in provisioning, with no warmup start and no cap yet.
func TestListIPAddressesReturnsANewAddressTheContractAccepts(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{
		pool: db.IpPool{ID: poolID, Status: poolStatusActive},
		addresses: []db.IpAddress{{
			ID: uuid.New(), IpAddress: mustAddr("203.0.113.20"), Status: addressStatusProvisioning,
			PoolID: &poolID,
		}},
	}
	handler := NewHandler(newService(t, store), nil, newErrors(t))

	res, err := handler.ListIPAddresses(context.Background(), gen.ListIPAddressesParams{PoolID: poolID})
	require.NoError(t, err)
	ok, isOK := res.(*gen.ListIPAddressesOKHeaders)
	require.True(t, isOK, "got %T", res)
	require.Len(t, ok.Response, 1)
	assert.Equal(t, gen.IPAddressStatusProvisioning, ok.Response[0].Status)
	assert.True(t, ok.Response[0].WarmupDailyCap.Null)
	assert.NoError(t, ok.Response[0].Validate())
}

func TestGetIPAddressShowsTodaysCapFromThePoolsSteps(t *testing.T) {
	poolID, addressID := uuid.New(), uuid.New()
	store := &fakeStore{
		pool: db.IpPool{ID: poolID, Status: poolStatusActive, WarmupSteps: []byte(`[{"day":1,"daily_cap":50},{"day":3,"daily_cap":500}]`)},
		address: db.IpAddress{
			ID: addressID, IpAddress: mustAddr("203.0.113.21"), Status: addressStatusActive, PoolID: &poolID,
			WarmupStartedAt: pgtype.Timestamptz{Time: time.Now().Add(-49 * time.Hour), Valid: true},
		},
	}
	handler := NewHandler(newService(t, store), nil, newErrors(t))

	res, err := handler.GetIPAddress(context.Background(), gen.GetIPAddressParams{PoolID: poolID, IPAddressID: addressID})

	require.NoError(t, err)
	got, ok := res.(*gen.GetIPAddressOKHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, int64(500), got.Response.WarmupDailyCap.Value, "49 hours after the start is day 3")
	assert.NoError(t, got.Response.Validate())
}

func TestCreateDedicatedIPLeaseReturns201WithLocation(t *testing.T) {
	tenantID, poolID := uuid.New(), uuid.New()
	store := &fakeStore{
		tenant:     db.Tenant{ID: tenantID, Slug: "acme"},
		pool:       db.IpPool{ID: poolID, Status: poolStatusProvisioning},
		derivedRef: "pool",
	}
	handler := NewHandler(newService(t, store), nil, newErrors(t))

	res, err := handler.CreateDedicatedIPLease(context.Background(), &gen.CreateDedicatedIPLeaseRequest{
		TenantSlug: gen.TenantSlug("acme"), PoolID: poolID,
	})
	require.NoError(t, err)
	created, ok := res.(*gen.DedicatedIPLeaseHeaders)
	require.True(t, ok, "got %T", res)
	location, _ := created.Location.Get()
	assert.Equal(t, "/v1/platform/dedicated-ip-leases/acme/"+poolID.String(), location)
	assert.Equal(t, "pool", created.Response.Ref)
}

func TestGetDedicatedIPLeaseNotFoundMapsTo404(t *testing.T) {
	store := &fakeStore{tenant: db.Tenant{ID: uuid.New()}, getLeaseErr: pgx.ErrNoRows}
	handler := NewHandler(newService(t, store), nil, newErrors(t))

	res, err := handler.GetDedicatedIPLease(context.Background(), gen.GetDedicatedIPLeaseParams{
		TenantSlug: gen.TenantSlug("acme"), PoolID: uuid.New(),
	})
	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "dedicated_ip_lease_not_found", notFound.Response.Code)
}
