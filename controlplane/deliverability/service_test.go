// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package deliverability

import (
	"context"
	"errors"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

type fakeStore struct {
	row db.GetTenantReputationStateForTenantRow
	err error
}

func (f fakeStore) GetTenantReputationStateForTenant(context.Context, uuid.UUID) (db.GetTenantReputationStateForTenantRow, error) {
	return f.row, f.err
}

func TestReputationReturnsTheWorkspaceState(t *testing.T) {
	workspaceID := uuid.New()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	svc, err := NewService(Options{Store: fakeStore{row: db.GetTenantReputationStateForTenantRow{
		TenantID: workspaceID, Score: 92, ConsecutiveNegativeCount: 1,
		SuccessfulDeliveryCount: 10, SuccessesSinceNegative: 2, NegativeFeedbackCount: 3,
		UpdatedAt: pgtype.Timestamptz{Time: now, Valid: true},
	}}})
	require.NoError(t, err)

	row, err := svc.Reputation(context.Background(), tenant.Tenant{ID: workspaceID})
	require.NoError(t, err)
	assert.Equal(t, int32(92), row.Score)
	assert.Equal(t, int64(3), row.NegativeFeedbackCount)
}

func TestReputationWrapsAStoreFailure(t *testing.T) {
	svc, err := NewService(Options{Store: fakeStore{err: errors.New("connection refused")}})
	require.NoError(t, err)
	_, err = svc.Reputation(context.Background(), tenant.Tenant{ID: uuid.New()})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connection refused")
}

func TestToAPICarriesTheOptionalTimes(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	out := toAPI(db.GetTenantReputationStateForTenantRow{
		TenantID: uuid.New(), Score: 100,
		LastPositiveAt: pgtype.Timestamptz{Time: now, Valid: true},
	})
	require.True(t, out.LastPositiveAt.Set)
	assert.Equal(t, now, out.LastPositiveAt.Value)
	assert.False(t, out.LastNegativeAt.Set)
}
