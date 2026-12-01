package ippool

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

func TestCreatePoolStartsProvisioningWithTheDefaultWeight(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{pool: db.IpPool{ID: poolID, Name: "pool-a", StreamType: streamTypeTransactional, Status: poolStatusProvisioning, Weight: defaultPoolWeight}}
	svc := newService(t, store)

	pool, err := svc.CreatePool(context.Background(), PoolInput{
		Name: " pool-a ", PoolType: poolTypeDedicated, StreamType: streamTypeTransactional,
	})
	require.NoError(t, err)
	require.NotNil(t, store.createParams)
	assert.Equal(t, "pool-a", store.createParams.Name, "the name is trimmed")
	assert.Equal(t, int32(defaultPoolWeight), store.createParams.Weight)
	assert.Equal(t, poolStatusProvisioning, pool.Status)
}

func TestCreatePoolRejectsInvalidInput(t *testing.T) {
	svc := newService(t, &fakeStore{})
	cases := map[string]PoolInput{
		"empty name":      {Name: " ", PoolType: poolTypeShared, StreamType: streamTypeTransactional},
		"long name":       {Name: string(make([]byte, 101)), PoolType: poolTypeShared, StreamType: streamTypeTransactional},
		"bad pool type":   {Name: "pool", PoolType: "personal", StreamType: streamTypeTransactional},
		"bad stream type": {Name: "pool", PoolType: poolTypeShared, StreamType: "bulk"},
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := svc.CreatePool(context.Background(), in)
			var invalid *api.ValidationError
			assert.ErrorAs(t, err, &invalid)
		})
	}
}

func TestCreatePoolMapsADuplicateName(t *testing.T) {
	svc := newService(t, &fakeStore{createErr: uniqueViolation(constraintPoolName)})
	_, err := svc.CreatePool(context.Background(), PoolInput{Name: "pool", PoolType: poolTypeShared, StreamType: streamTypeTransactional})
	require.ErrorIs(t, err, ErrPoolNameTaken)
}

func TestReconcilePoolPreservesTheWeightAndMapsRefusals(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{pool: db.IpPool{ID: poolID, Name: "pool", StreamType: streamTypeTransactional, Status: poolStatusActive, Weight: 42}}
	svc := newService(t, store)

	_, err := svc.ReconcilePool(context.Background(), poolID, PoolInput{
		Name: "pool", PoolType: poolTypeShared, StreamType: streamTypeTransactional, Status: poolStatusDraining,
	})
	require.NoError(t, err)
	require.NotNil(t, store.reconcile)
	assert.Equal(t, int32(42), store.reconcile.Weight, "the contract has no weight, so the stored one is kept")
	assert.Equal(t, poolStatusDraining, store.reconcile.Status)

	store.reconcileErr = pgx.ErrNoRows
	_, err = svc.ReconcilePool(context.Background(), poolID, PoolInput{
		Name: "pool", PoolType: poolTypeShared, StreamType: streamTypeTransactional, Status: poolStatusActive,
	})
	require.ErrorIs(t, err, ErrPoolTransition)
}

func TestReconcilePoolRejectsRetired(t *testing.T) {
	svc := newService(t, &fakeStore{})
	_, err := svc.ReconcilePool(context.Background(), uuid.New(), PoolInput{
		Name: "pool", PoolType: poolTypeShared, StreamType: streamTypeTransactional, Status: "retired",
	})
	var invalid *api.ValidationError
	assert.ErrorAs(t, err, &invalid, "retired is not a stored pool state; deleting a drained pool removes it")
}

func TestDeletePoolNeedsADrainedEmptyPool(t *testing.T) {
	poolID := uuid.New()
	svc := newService(t, &fakeStore{pool: db.IpPool{ID: poolID, Status: poolStatusDraining}})
	require.NoError(t, svc.DeletePool(context.Background(), poolID))

	store := &fakeStore{pool: db.IpPool{ID: poolID, Status: poolStatusDraining}, deleteErr: pgx.ErrNoRows}
	svc = newService(t, store)
	require.ErrorIs(t, svc.DeletePool(context.Background(), poolID), ErrPoolDeleteConflict)

	svc = newService(t, &fakeStore{poolErr: pgx.ErrNoRows})
	require.ErrorIs(t, svc.DeletePool(context.Background(), poolID), ErrPoolNotFound)
}

func TestPoolTypeFollowsTheLease(t *testing.T) {
	poolID := uuid.New()
	svc := newService(t, &fakeStore{})
	poolType, err := svc.PoolType(context.Background(), poolID)
	require.NoError(t, err)
	assert.Equal(t, poolTypeShared, poolType)

	svc = newService(t, &fakeStore{leasesByPool: []db.DedicatedIpLease{{TenantID: uuid.New(), PoolID: poolID, Ref: "pool"}}})
	poolType, err = svc.PoolType(context.Background(), poolID)
	require.NoError(t, err)
	assert.Equal(t, poolTypeDedicated, poolType)
}

func TestListPoolsRejectsAnInvalidCursor(t *testing.T) {
	svc := newService(t, &fakeStore{})
	page, err := api.ParsePage(10, "", poolPageKey, 2, false)
	require.NoError(t, err)
	page.Cursor = []string{"pool", "not-a-uuid"}
	_, err = svc.ListPools(context.Background(), page)
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
}

func TestListPoolsPassesTheCursor(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{}
	svc := newService(t, store)
	page, err := api.ParsePage(10, "", poolPageKey, 2, false)
	require.NoError(t, err)
	page.Cursor = []string{"pool-a", poolID.String()}
	_, err = svc.ListPools(context.Background(), page)
	require.NoError(t, err)
	require.NotNil(t, store.listParams)
	assert.True(t, store.listParams.HasCursor)
	assert.Equal(t, "pool-a", store.listParams.AfterName)
	assert.Equal(t, poolID, store.listParams.AfterID)
	assert.Equal(t, int32(11), store.listParams.Limit)
}

func TestReconcilePoolCreatesANewProvisioningPoolWithTheDefaultWeight(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{
		poolErr: pgx.ErrNoRows,
		pool:    db.IpPool{ID: poolID, Name: "pool", StreamType: streamTypeTransactional, Status: poolStatusProvisioning, Weight: defaultPoolWeight},
	}
	svc := newService(t, store)
	_, err := svc.ReconcilePool(context.Background(), poolID, PoolInput{
		Name: "pool", PoolType: poolTypeShared, StreamType: streamTypeTransactional, Status: poolStatusProvisioning,
	})
	require.NoError(t, err)
	require.NotNil(t, store.reconcile)
	assert.Equal(t, int32(defaultPoolWeight), store.reconcile.Weight)
}
