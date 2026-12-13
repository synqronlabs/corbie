// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ippool

import (
	"context"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

func TestListLeasedPoolsScopesByWorkspaceAndCursor(t *testing.T) {
	store := &fakeStore{}
	svc := newService(t, store)
	workspace := tenant.Tenant{ID: uuid.New()}
	id := uuid.New()

	_, err := svc.ListLeasedPools(context.Background(), workspace, api.Page{Size: 10})
	require.NoError(t, err)
	require.NotNil(t, store.leasedPoolArgs)
	assert.Equal(t, workspace.ID, store.leasedPoolArgs.TenantID)
	assert.False(t, store.leasedPoolArgs.HasCursor)

	_, err = svc.ListLeasedPools(context.Background(), workspace, api.Page{Size: 10, Cursor: []string{"Pool B", id.String()}})
	require.NoError(t, err)
	assert.True(t, store.leasedPoolArgs.HasCursor)
	assert.Equal(t, "Pool B", store.leasedPoolArgs.AfterName)
	assert.Equal(t, id, store.leasedPoolArgs.AfterID)
	assert.Equal(t, int32(11), store.leasedPoolArgs.Limit)
}

func TestListTenantDedicatedIPPoolsHandlerMaps(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{leasedPools: []db.ListDedicatedIPPoolsByTenantRow{
		{ID: poolID, Name: "Dedicated outbound", StreamType: "marketing", Ref: "dedicated-outbound"},
	}}
	handler := NewHandler(newService(t, store), nil, newErrors(t))
	workspace := tenant.Tenant{ID: uuid.New()}

	res, err := handler.ListTenantDedicatedIPPools(tenant.WithTenant(context.Background(), workspace), gen.ListTenantDedicatedIPPoolsParams{})
	require.NoError(t, err)
	ok, isOK := res.(*gen.ListTenantDedicatedIPPoolsOKHeaders)
	require.True(t, isOK)
	require.Len(t, ok.Response, 1)
	assert.Equal(t, poolID.String(), ok.Response[0].ID.String())
	assert.Equal(t, "Dedicated outbound", ok.Response[0].Name)
	assert.Equal(t, gen.TenantDedicatedIPPoolStreamTypeMarketing, ok.Response[0].StreamType)
	assert.Equal(t, "dedicated-outbound", ok.Response[0].Ref)
	require.NotNil(t, store.leasedPoolArgs)
	assert.Equal(t, workspace.ID, store.leasedPoolArgs.TenantID)
}

func TestLeasedPoolPageBindsTheWorkspace(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	page, err := ParseLeasedPoolPage(workspace, 2, "")
	require.NoError(t, err)
	assert.False(t, page.HasCursor())

	other := tenant.Tenant{ID: uuid.New()}
	_, err = ParseLeasedPoolPage(other, 2, "token")
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
}
