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

func TestCreatePoolStartsProvisioningWithTheDefaultWeight(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{pool: db.IpPool{ID: poolID, Name: "pool-a", StreamType: streamTypeTransactional, Status: poolStatusProvisioning, Weight: defaultPoolWeight}}
	svc := newService(t, store)

	pool, err := svc.CreatePool(context.Background(), PoolInput{
		Name: " pool-a ", StreamType: streamTypeTransactional,
	})
	require.NoError(t, err)
	require.NotNil(t, store.createParams)
	assert.Equal(t, "pool-a", store.createParams.Name, "the name is trimmed")
	assert.Equal(t, int32(defaultPoolWeight), store.createParams.Weight)
	assert.Nil(t, store.createParams.WarmupSteps, "a pool without steps sends without a cap")
	assert.Equal(t, poolStatusProvisioning, pool.Status)
}

func TestCreatePoolStoresItsWarmupSteps(t *testing.T) {
	store := &fakeStore{pool: db.IpPool{ID: uuid.New(), Name: "pool"}}
	svc := newService(t, store)

	_, err := svc.CreatePool(context.Background(), PoolInput{
		Name: "pool", StreamType: streamTypeMarketing, Weight: new(int32(5)),
		WarmupSteps: []WarmupStep{{Day: 1, DailyCap: 50}, {Day: 2, DailyCap: 50}, {Day: 4, DailyCap: 400}},
	})

	require.NoError(t, err)
	assert.Equal(t, int32(5), store.createParams.Weight)
	assert.JSONEq(t, `[{"day":1,"daily_cap":50},{"day":2,"daily_cap":50},{"day":4,"daily_cap":400}]`, string(store.createParams.WarmupSteps),
		"a cap may hold for a step")
}

func TestCreatePoolRejectsInvalidInput(t *testing.T) {
	svc := newService(t, &fakeStore{})
	cases := map[string]PoolInput{
		"empty name":      {Name: " ", StreamType: streamTypeTransactional},
		"long name":       {Name: string(make([]byte, 101)), StreamType: streamTypeTransactional},
		"bad stream type": {Name: "pool", StreamType: "bulk"},
		"weight too big":  {Name: "pool", StreamType: streamTypeTransactional, Weight: new(int32(maxPoolWeight + 1))},
		"zero weight":     {Name: "pool", StreamType: streamTypeTransactional, Weight: new(int32(0))},
		"relay warmup":    {Name: "pool", StreamType: streamTypeRelay, WarmupSteps: []WarmupStep{{Day: 1, DailyCap: 50}}},
		"no day 1":        {Name: "pool", StreamType: streamTypeTransactional, WarmupSteps: []WarmupStep{{Day: 2, DailyCap: 50}}},
		"days repeat":     {Name: "pool", StreamType: streamTypeTransactional, WarmupSteps: []WarmupStep{{Day: 1, DailyCap: 50}, {Day: 1, DailyCap: 60}}},
		"caps fall":       {Name: "pool", StreamType: streamTypeTransactional, WarmupSteps: []WarmupStep{{Day: 1, DailyCap: 50}, {Day: 2, DailyCap: 40}}},
		"zero cap":        {Name: "pool", StreamType: streamTypeTransactional, WarmupSteps: []WarmupStep{{Day: 1, DailyCap: 0}}},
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
	_, err := svc.CreatePool(context.Background(), PoolInput{Name: "pool", StreamType: streamTypeTransactional})
	require.ErrorIs(t, err, ErrPoolNameTaken)
}

func TestReconcilePoolStoresTheDeclaredWeightAndStepsAndMapsRefusals(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{pool: db.IpPool{ID: poolID, Name: "pool", StreamType: streamTypeTransactional, Status: poolStatusActive, Weight: 42}}
	svc := newService(t, store)

	_, err := svc.ReconcilePool(context.Background(), poolID, PoolInput{
		Name: "pool", StreamType: streamTypeTransactional, Status: poolStatusDraining, Weight: new(int32(250)),
		WarmupSteps: []WarmupStep{{Day: 1, DailyCap: 50}, {Day: 3, DailyCap: 500}},
	})
	require.NoError(t, err)
	require.NotNil(t, store.reconcile)
	assert.Equal(t, int32(250), store.reconcile.Weight)
	assert.Equal(t, poolStatusDraining, store.reconcile.Status)
	assert.JSONEq(t, `[{"day":1,"daily_cap":50},{"day":3,"daily_cap":500}]`, string(store.reconcile.WarmupSteps))

	_, err = svc.ReconcilePool(context.Background(), poolID, PoolInput{
		Name: "pool", StreamType: streamTypeTransactional, Status: poolStatusDraining, Weight: new(int32(250)),
	})
	require.NoError(t, err)
	assert.Nil(t, store.reconcile.WarmupSteps, "declaring no steps removes the warmup")

	store.reconcileErr = pgx.ErrNoRows
	_, err = svc.ReconcilePool(context.Background(), poolID, PoolInput{
		Name: "pool", StreamType: streamTypeTransactional, Status: poolStatusActive, Weight: new(int32(250)),
	})
	require.ErrorIs(t, err, ErrPoolTransition)
}

func TestReconcilePoolRequiresTheWeight(t *testing.T) {
	svc := newService(t, &fakeStore{})
	_, err := svc.ReconcilePool(context.Background(), uuid.New(), PoolInput{
		Name: "pool", StreamType: streamTypeTransactional, Status: poolStatusActive,
	})
	var invalid *api.ValidationError
	assert.ErrorAs(t, err, &invalid)
}

func TestReconcilePoolRejectsRetired(t *testing.T) {
	svc := newService(t, &fakeStore{})
	_, err := svc.ReconcilePool(context.Background(), uuid.New(), PoolInput{
		Name: "pool", StreamType: streamTypeTransactional, Status: "retired", Weight: new(int32(100)),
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

func TestDedicatedFollowsTheLease(t *testing.T) {
	poolID := uuid.New()
	svc := newService(t, &fakeStore{})
	dedicated, err := svc.Dedicated(context.Background(), poolID)
	require.NoError(t, err)
	assert.False(t, dedicated)

	svc = newService(t, &fakeStore{leasesByPool: []db.DedicatedIpLease{{TenantID: uuid.New(), PoolID: poolID, Ref: "pool"}}})
	dedicated, err = svc.Dedicated(context.Background(), poolID)
	require.NoError(t, err)
	assert.True(t, dedicated)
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

func TestReconcilePoolCreatesANewProvisioningPool(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{
		poolErr: pgx.ErrNoRows,
		pool:    db.IpPool{ID: poolID, Name: "pool", StreamType: streamTypeTransactional, Status: poolStatusProvisioning, Weight: defaultPoolWeight},
	}
	svc := newService(t, store)
	_, err := svc.ReconcilePool(context.Background(), poolID, PoolInput{
		Name: "pool", StreamType: streamTypeTransactional, Status: poolStatusProvisioning, Weight: new(int32(30)),
	})
	require.NoError(t, err)
	require.NotNil(t, store.reconcile)
	assert.Equal(t, int32(30), store.reconcile.Weight)
}
