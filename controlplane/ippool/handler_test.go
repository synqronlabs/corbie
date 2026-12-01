package ippool

import (
	"context"
	"testing"
	stduuid "uuid"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api/gen"
	db "corbie.sh/store/postgres/gen"
)

func TestGetIPPoolNotFoundMapsTo404(t *testing.T) {
	handler := NewHandler(newService(t, &fakeStore{poolErr: pgx.ErrNoRows}), nil, newErrors(t))
	res, err := handler.GetIPPool(context.Background(), gen.GetIPPoolParams{PoolID: stduuid.UUID(uuid.New())})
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
		Name: "pool-a", PoolType: gen.CreateIPPoolRequestPoolTypeDedicated, StreamType: gen.CreateIPPoolRequestStreamTypeTransactional,
	})
	require.NoError(t, err)
	created, ok := res.(*gen.IPPoolHeaders)
	require.True(t, ok, "got %T", res)
	location, _ := created.Location.Get()
	assert.Equal(t, "/v1/platform/ip-pools/"+poolID.String(), location)
	assert.Equal(t, gen.IPPoolPoolTypeShared, created.Response.PoolType, "a pool is dedicated only when leased")
}

func TestListIPAddressesKeepsStoredStatesTheContractOmits(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{
		pool: db.IpPool{ID: poolID, Status: poolStatusActive},
		addresses: []db.IpAddress{{
			ID: uuid.New(), IpAddress: mustAddr("203.0.113.20"), Status: addressStatusProvisioning,
			PoolID: pgtype.UUID{Bytes: poolID, Valid: true},
		}},
	}
	handler := NewHandler(newService(t, store), nil, newErrors(t))

	res, err := handler.ListIPAddresses(context.Background(), gen.ListIPAddressesParams{PoolID: stduuid.UUID(poolID)})
	require.NoError(t, err)
	ok, isOK := res.(*gen.ListIPAddressesOKHeaders)
	require.True(t, isOK, "got %T", res)
	require.Len(t, ok.Response, 1)
	assert.Equal(t, gen.IPAddressStatus(addressStatusProvisioning), ok.Response[0].Status,
		"the stored provisioning state is passed through; the contract must add it")
}

func TestUpdateIPAddressReputationScoreMapsTo422(t *testing.T) {
	poolID, addressID := uuid.New(), uuid.New()
	store := &fakeStore{address: db.IpAddress{ID: addressID}}
	handler := NewHandler(newService(t, store), nil, newErrors(t))

	res, err := handler.UpdateIPAddressReputationScore(context.Background(),
		&gen.UpdateIPAddressReputationScoreRequest{ReputationScore: 90},
		gen.UpdateIPAddressReputationScoreParams{PoolID: stduuid.UUID(poolID), IPAddressID: stduuid.UUID(addressID)},
	)
	require.NoError(t, err)
	unprocessable, ok := res.(*gen.UnprocessableContentHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "reputation_not_stored", unprocessable.Response.Code)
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
		TenantSlug: gen.TenantSlug("acme"), PoolID: stduuid.UUID(poolID),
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
		TenantSlug: gen.TenantSlug("acme"), PoolID: stduuid.UUID(uuid.New()),
	})
	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "dedicated_ip_lease_not_found", notFound.Response.Code)
}
