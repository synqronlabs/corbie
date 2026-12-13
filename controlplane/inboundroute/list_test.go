// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package inboundroute

import (
	"context"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

// rows returns three routes to page through, in the list's order.
func rows() []db.InboundRoute {
	return []db.InboundRoute{
		{DomainName: "a.example.test", ID: uuid.MustParse("00000000-0000-7000-8000-000000000001")},
		{DomainName: "b.example.test", ID: uuid.MustParse("00000000-0000-7000-8000-000000000002")},
		{DomainName: "c.example.test", ID: uuid.MustParse("00000000-0000-7000-8000-000000000003")},
	}
}

func boolPtr(value bool) *bool { return &value }

func TestListUsesTheUnfilteredQueryWithoutAFilter(t *testing.T) {
	store := &fakeStore{listRows: rows()}
	workspace := workspace()
	page, err := ParsePage(workspace, Filter{}, 2, "")
	require.NoError(t, err)

	got, err := newTestService(t, store).List(context.Background(), workspace, Filter{}, page)
	require.NoError(t, err)
	require.Len(t, got, 3, "the query returns one row beyond the page")
	require.NotNil(t, store.listed)
	assert.Nil(t, store.listedFiltered)
	assert.Equal(t, workspace.ID, store.listed.TenantID)
	assert.False(t, store.listed.HasCursor)
	assert.Equal(t, int32(3), store.listed.Limit)
}

func TestListCombinesEveryFilterWithAnd(t *testing.T) {
	store := &fakeStore{}
	workspace, listenerID := workspace(), uuid.New()
	filter := Filter{
		Search: stringPtr("Inbound"), MTAListenerID: &listenerID, DomainName: stringPtr("inbound.example.test"), IsVerified: boolPtr(true),
	}
	page, err := ParsePage(workspace, filter, 10, "")
	require.NoError(t, err)

	_, err = newTestService(t, store).List(context.Background(), workspace, filter, page)
	require.NoError(t, err)
	require.NotNil(t, store.listedFiltered)
	assert.Nil(t, store.listed)
	assert.Equal(t, workspace.ID, store.listedFiltered.TenantID)
	assert.Equal(t, "%inbound%", *store.listedFiltered.SearchPattern, "search is a case-insensitive pattern")
	assert.Equal(t, listenerID, *store.listedFiltered.MtaListenerID)
	assert.NotNil(t, store.listedFiltered.MtaListenerID)
	assert.Equal(t, "inbound.example.test", *store.listedFiltered.DomainName)
	assert.True(t, *store.listedFiltered.IsVerified)
	assert.Equal(t, int32(11), store.listedFiltered.Limit)
}

func TestListContinuesAfterThePageToken(t *testing.T) {
	store := &fakeStore{}
	workspace, filter := workspace(), Filter{}
	page, err := ParsePage(workspace, filter, 2, "")
	require.NoError(t, err)
	_, tokens, err := api.Paginate(rows(), page, func(row db.InboundRoute) []string {
		return []string{row.DomainName, row.ID.String()}
	})
	require.NoError(t, err)
	require.NotEmpty(t, tokens.Next)

	page, err = ParsePage(workspace, filter, 2, tokens.Next)
	require.NoError(t, err)
	require.True(t, page.HasCursor())

	_, err = newTestService(t, store).List(context.Background(), workspace, filter, page)
	require.NoError(t, err)
	require.NotNil(t, store.listed)
	assert.True(t, store.listed.HasCursor)
	assert.Equal(t, "b.example.test", store.listed.AfterDomainName)
	assert.Equal(t, rows()[1].ID, store.listed.AfterID)
}

func TestAPageTokenIsBoundToItsWorkspaceAndFilter(t *testing.T) {
	page, err := ParsePage(workspace(), Filter{IsVerified: boolPtr(true)}, 2, "")
	require.NoError(t, err)
	_, tokens, err := api.Paginate(rows(), page, func(row db.InboundRoute) []string {
		return []string{row.DomainName, row.ID.String()}
	})
	require.NoError(t, err)

	_, err = ParsePage(workspace(), Filter{}, 2, tokens.Next)
	require.ErrorIs(t, err, api.ErrInvalidPageToken, "a token from another filter does not page this list")
	_, err = ParsePage(workspace(), Filter{IsVerified: boolPtr(true)}, 5, tokens.Next)
	require.ErrorIs(t, err, api.ErrInvalidPageToken, "a token from another page size does not page this list")
}

func TestCursorRejectsANonUUIDRouteID(t *testing.T) {
	_, _, err := cursor(api.Page{Cursor: []string{"inbound.example.test", "not-a-uuid"}})
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
}

func TestFilterActiveOnlyWhenItNarrows(t *testing.T) {
	assert.False(t, Filter{}.active())
	assert.True(t, Filter{Search: stringPtr("inbound")}.active())
	assert.True(t, Filter{MTAListenerID: new(uuid.UUID)}.active())
	assert.True(t, Filter{DomainName: stringPtr("inbound.example.test")}.active())
	assert.True(t, Filter{IsVerified: boolPtr(false)}.active())
}

func stringPtr(value string) *string { return &value }
