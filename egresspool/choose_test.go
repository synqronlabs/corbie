// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package egresspool_test

import (
	"context"
	"errors"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/egresspool"
	db "corbie.sh/store/postgres/gen"
)

type fakePools struct {
	leased []db.ListLeasedIPPoolsForStreamTypeRow
	shared []egresspool.Candidate
	err    error
	asked  db.ListLeasedIPPoolsForStreamTypeParams
}

func (f *fakePools) ListLeasedIPPoolsForStreamType(_ context.Context, arg db.ListLeasedIPPoolsForStreamTypeParams) ([]db.ListLeasedIPPoolsForStreamTypeRow, error) {
	f.asked = arg
	return f.leased, f.err
}

func (f *fakePools) ListIPPoolsByStreamType(context.Context, string) ([]db.ListIPPoolsByStreamTypeRow, error) {
	return f.shared, nil
}

func leasedRow(name string, eligible bool) db.ListLeasedIPPoolsForStreamTypeRow {
	return db.ListLeasedIPPoolsForStreamTypeRow{
		IpPool: db.IpPool{
			ID: uuid.New(), Name: name, StreamType: egresspool.StreamTypeTransactional, Status: "active", Weight: 100,
		},
		EffectiveWeight: 100, Eligible: eligible,
	}
}

func sharedPool(name string) egresspool.Candidate {
	return egresspool.Candidate{
		IpPool:          db.IpPool{ID: uuid.New(), Name: name, StreamType: egresspool.StreamTypeTransactional, Status: "active", Weight: 100},
		EffectiveWeight: 100,
	}
}

func TestChooseUsesTheSharedPoolsWithoutALease(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	pools := &fakePools{shared: []egresspool.Candidate{sharedPool("shared")}}

	got, err := egresspool.Choose(t.Context(), pools, tenant, " Transactional ", "r@example.test")
	require.NoError(t, err)
	assert.Equal(t, "shared", got.Name)
	assert.Equal(t, db.ListLeasedIPPoolsForStreamTypeParams{TenantID: tenant, StreamType: "transactional"}, pools.asked)
}

func TestChooseSendsOnlyFromEligibleLeasedPools(t *testing.T) {
	t.Parallel()
	pools := &fakePools{
		leased: []db.ListLeasedIPPoolsForStreamTypeRow{leasedRow("paused", false), leasedRow("dedicated", true)},
		shared: []egresspool.Candidate{sharedPool("shared")},
	}
	for range 50 {
		got, err := egresspool.Choose(t.Context(), pools, uuid.New(), egresspool.StreamTypeTransactional, uuid.New().String()+"@example.test")
		require.NoError(t, err)
		assert.Equal(t, "dedicated", got.Name)
	}
}

func TestChooseRefusesWhenNoLeasedPoolCanSend(t *testing.T) {
	t.Parallel()
	pools := &fakePools{
		leased: []db.ListLeasedIPPoolsForStreamTypeRow{leasedRow("paused", false)},
		shared: []egresspool.Candidate{sharedPool("shared")},
	}
	_, err := egresspool.Choose(t.Context(), pools, uuid.New(), egresspool.StreamTypeTransactional, "r@example.test")
	require.ErrorIs(t, err, egresspool.ErrLeasedPoolsUnavailable)
	assert.NotErrorIs(t, err, egresspool.ErrNoEligibleIPPools)
}

func TestChooseReportsAStoreError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	_, err := egresspool.Choose(t.Context(), &fakePools{err: boom}, uuid.New(), egresspool.StreamTypeTransactional, "r@example.test")
	require.ErrorIs(t, err, boom)
}

func TestChooseRejectsAnUnknownStreamType(t *testing.T) {
	t.Parallel()
	_, err := egresspool.Choose(t.Context(), &fakePools{}, uuid.New(), "bulk", "r@example.test")
	require.ErrorIs(t, err, egresspool.ErrInvalidStreamType)
}

// corbie.deliver:shared() sends from the shared pools even when the workspace leases one.
func TestChooseSharedIgnoresLeasedPools(t *testing.T) {
	t.Parallel()
	pools := &fakePools{
		leased: []db.ListLeasedIPPoolsForStreamTypeRow{leasedRow("dedicated", true)},
		shared: []egresspool.Candidate{sharedPool("platform")},
	}
	got, err := egresspool.ChooseShared(t.Context(), pools, " Transactional ", "r@example.test")
	require.NoError(t, err)
	assert.Equal(t, "platform", got.Name)
	assert.Zero(t, pools.asked, "leases are not consulted")
}
