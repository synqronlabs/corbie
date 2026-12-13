// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package suppression

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

func TestFilterPageKeyBindsWorkspaceAndFilters(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	search, reason := "example", "bounce"

	plain := Filter{}.pageKey(workspace)
	searched := Filter{Search: &search}.pageKey(workspace)
	filtered := Filter{Search: &search, Reason: &reason}.pageKey(workspace)

	assert.Contains(t, plain, workspace.ID.String())
	assert.NotEqual(t, plain, searched)
	assert.NotEqual(t, searched, filtered)
}

func TestListTenantChoosesTheQueryForTheFilterAndDirection(t *testing.T) {
	added := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	cursor := api.Page{Size: 10, Cursor: []string{added.Format(time.RFC3339Nano), "user@example.test"}}
	reverse := api.Page{Size: 10, Cursor: cursor.Cursor, Reverse: true}
	search, reason := "Example", "bounce"

	tests := []struct {
		name      string
		filter    Filter
		page      api.Page
		wantQuery string
	}{
		{name: "unfiltered forward", page: cursor, wantQuery: "forward"},
		{name: "unfiltered reverse", page: reverse, wantQuery: "reverse"},
		{name: "filtered forward", filter: Filter{Search: &search, Reason: &reason}, page: cursor, wantQuery: "filtered"},
		{name: "filtered reverse", filter: Filter{Search: &search, Reason: &reason}, page: reverse, wantQuery: "filtered-reverse"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := newFakeStore()
			svc := newTestService(t, store)

			_, err := svc.ListTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, test.filter, test.page)
			require.NoError(t, err)
			assert.Equal(t, test.wantQuery, store.listQuery)
		})
	}
}

func TestListTenantPassesTheFilterAndCursor(t *testing.T) {
	added := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	search, reason := "Example", "bounce"
	store := newFakeStore()
	svc := newTestService(t, store)

	page := api.Page{Size: 10, Cursor: []string{added.Format(time.RFC3339Nano), "user@example.test"}}
	_, err := svc.ListTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, Filter{Search: &search, Reason: &reason}, page)
	require.NoError(t, err)

	args, ok := store.listTenantArgs.(db.ListFilteredTenantSuppressionsParams)
	require.True(t, ok)
	require.NotNil(t, args.SearchPattern)
	assert.Equal(t, "%example%", *args.SearchPattern)
	require.NotNil(t, args.Reason)
	assert.Equal(t, "bounce", *args.Reason)
	assert.True(t, args.HasCursor)
	assert.True(t, args.AfterAddedAt.Valid)
	assert.Equal(t, added, args.AfterAddedAt.Time)
	assert.Equal(t, "user@example.test", args.AfterEmailAddress)
	assert.Equal(t, int32(11), args.Limit)
}

func TestListTenantReverseUsesBeforeCursor(t *testing.T) {
	added := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	store := newFakeStore()
	svc := newTestService(t, store)

	page := api.Page{Size: 10, Cursor: []string{added.Format(time.RFC3339Nano), "user@example.test"}, Reverse: true}
	_, err := svc.ListTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, Filter{}, page)
	require.NoError(t, err)

	args, ok := store.listTenantArgs.(db.ListTenantSuppressionsReverseParams)
	require.True(t, ok)
	assert.True(t, args.HasCursor)
	assert.True(t, args.BeforeAddedAt.Valid)
	assert.Equal(t, "user@example.test", args.BeforeEmailAddress)
}

func TestListTenantRejectsAnInvalidCursor(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store)

	_, err := svc.ListTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, Filter{}, api.Page{Size: 10, Cursor: []string{"not a time", "user@example.test"}})
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
	assert.Zero(t, store.tenantCalls)
}

func TestListTenantBlankSearchIsNoFilter(t *testing.T) {
	blank := "   "
	store := newFakeStore()
	svc := newTestService(t, store)

	_, err := svc.ListTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, Filter{Search: &blank}, apiPage())
	require.NoError(t, err)
	assert.Equal(t, "forward", store.listQuery, "a blank search uses the unfiltered query")
}

func TestListTenantRejectsAShortSearchAsABadRequest(t *testing.T) {
	short := "ab"
	store := newFakeStore()
	svc := newTestService(t, store)

	_, err := svc.ListTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, Filter{Search: &short}, apiPage())
	require.ErrorIs(t, err, ErrInvalidSearch)
	assert.Zero(t, store.tenantCalls)
}

func TestListGlobalPassesTheCursor(t *testing.T) {
	added := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	store := newFakeStore()
	svc := newTestService(t, store)

	page := api.Page{Size: 10, Cursor: []string{added.Format(time.RFC3339Nano), "user@example.test"}}
	_, err := svc.ListGlobal(context.Background(), page)
	require.NoError(t, err)
	assert.True(t, store.listGlobalArgs.HasCursor)
	assert.True(t, store.listGlobalArgs.AfterAddedAt.Valid)
	assert.Equal(t, "user@example.test", store.listGlobalArgs.AfterEmailAddress)
	assert.Equal(t, int32(11), store.listGlobalArgs.Limit)
}
