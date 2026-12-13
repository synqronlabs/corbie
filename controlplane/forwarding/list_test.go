// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package forwarding

import (
	"context"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

func TestGetReportsTheLatestDeliveryState(t *testing.T) {
	tenantID := uuid.New()
	store := newFakeStore()
	store.byTenant, store.byTenantErr = storedDestination(tenantID), nil
	store.latest, store.latestErr = queuedJob(store.byTenant.ID, testNow), nil
	store.latest.Status = "cancelled"
	svc := newTestService(t, store, true)

	destination, err := svc.Get(context.Background(), tenant.Tenant{ID: tenantID}, store.byTenant.ID)

	require.NoError(t, err)
	assert.Equal(t, "superseded", destination.DeliveryStatus, "a cancelled reminder is the contract's superseded")
}

func TestListReadsThePageInReferenceOrder(t *testing.T) {
	tenantID := uuid.New()
	store := newFakeStore()
	store.listRows = []db.ListSMTPForwardDestinationsByTenantRow{
		{ID: uuid.New(), TenantID: tenantID, DestinationRef: "fwd_ops", DisplayName: "Operations", VerificationStatus: "pending", DeliveryStatus: "queued"},
	}
	var params db.ListSMTPForwardDestinationsByTenantParams
	svc := newTestService(t, store, true)
	svc.store = &recordingStore{fakeStore: store, listParams: &params}

	rows, err := svc.List(context.Background(), tenant.Tenant{ID: tenantID}, api.Page{Size: 1})

	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "fwd_ops", rows[0].DestinationRef)
	assert.Equal(t, "queued", rows[0].DeliveryStatus)
	assert.Equal(t, int32(2), params.Limit, "the query reads one row beyond the page")
	assert.False(t, params.HasCursor)
}

func TestListContinuesAfterItsCursor(t *testing.T) {
	tenantID, destinationID := uuid.New(), uuid.New()
	store := newFakeStore()
	var params db.ListSMTPForwardDestinationsByTenantParams
	svc := newTestService(t, store, true)
	svc.store = &recordingStore{fakeStore: store, listParams: &params}
	page := api.Page{Size: 1, Cursor: []string{"fwd_ops", destinationID.String()}}

	_, err := svc.List(context.Background(), tenant.Tenant{ID: tenantID}, page)

	require.NoError(t, err)
	assert.True(t, params.HasCursor)
	assert.Equal(t, "fwd_ops", params.AfterDestinationRef)
	assert.Equal(t, destinationID, params.AfterID)
}

func TestListRejectsACursorThatIsNotThisLists(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store, true)

	_, err := svc.List(context.Background(), tenant.Tenant{ID: uuid.New()}, api.Page{Size: 1, Cursor: []string{"fwd_ops", "not-an-id"}})

	require.ErrorIs(t, err, api.ErrInvalidPageToken)
}

// recordingStore captures the list parameters a page produced.
type recordingStore struct {
	*fakeStore
	listParams *db.ListSMTPForwardDestinationsByTenantParams
}

func (r *recordingStore) ListSMTPForwardDestinationsByTenant(ctx context.Context, arg db.ListSMTPForwardDestinationsByTenantParams) ([]db.ListSMTPForwardDestinationsByTenantRow, error) {
	*r.listParams = arg
	return r.fakeStore.ListSMTPForwardDestinationsByTenant(ctx, arg)
}
