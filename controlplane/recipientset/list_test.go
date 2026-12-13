// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// pageOf reads one API page for a filter and rows the way the handler does, returning the tokens.
func pageOf(t *testing.T, page api.Page, rows []db.RecipientSet) api.PageTokens {
	t.Helper()
	_, tokens, err := api.Paginate(rows, page, func(row db.RecipientSet) []string { return []string{row.SetRef} })
	require.NoError(t, err)
	return tokens
}

// TestParsePageBindsTokensToTheList checks that a token pages only the request that issued it and
// that both directions, including the last-page token, are accepted: the contract declares the
// previous- and last-page headers for both lists.
func TestParsePageBindsTokensToTheList(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	filter := Filter{Search: stringPtr("vip")}
	page, err := ParsePage(workspace, filter, 2, "")
	require.NoError(t, err)

	rows := []db.RecipientSet{{SetRef: "a"}, {SetRef: "b"}, {SetRef: "c"}}
	tokens := pageOf(t, page, rows)
	require.NotEmpty(t, tokens.Next)
	require.NotEmpty(t, tokens.Last)
	require.Empty(t, tokens.Previous, "the first page has no previous page")

	_, err = ParsePage(workspace, filter, 2, tokens.Next)
	require.NoError(t, err, "the next page continues the same list")

	_, err = ParsePage(workspace, filter, 2, tokens.Last)
	require.NoError(t, err, "the last page is a reversed token with no cursor")

	_, err = ParsePage(workspace, Filter{Search: stringPtr("other")}, 2, tokens.Next)
	require.ErrorIs(t, err, api.ErrInvalidPageToken, "a token does not page another filter")

	_, err = ParsePage(workspace, filter, 3, tokens.Next)
	require.ErrorIs(t, err, api.ErrInvalidPageToken, "a token does not page another size")

	_, err = ParsePage(tenant.Tenant{ID: uuid.New()}, filter, 2, tokens.Next)
	require.ErrorIs(t, err, api.ErrInvalidPageToken, "a token does not page another workspace")
}

func TestListMapsSearchAndCursorToTheFilteredQuery(t *testing.T) {
	store := &fakeStore{rows: []db.RecipientSet{{SetRef: "priority"}}}
	svc := newTestService(t, store)
	workspace := tenant.Tenant{ID: uuid.New()}
	page, err := ParsePage(workspace, Filter{Search: stringPtr("VIP")}, 2, "")
	require.NoError(t, err)
	page.Cursor = []string{"priority"}

	rows, err := svc.List(context.Background(), workspace, Filter{Search: stringPtr("VIP")}, page)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	require.Len(t, store.listFiltered, 1)
	params := store.listFiltered[0]
	assert.Equal(t, "%vip%", params.SearchPattern)
	assert.True(t, params.HasCursor)
	assert.Equal(t, "priority", params.AfterSetRef)
	assert.Equal(t, int32(3), params.Limit, "the query reads one row beyond the page")
	assert.Empty(t, store.listAll, "a search does not read the unfiltered list")
}

func TestListWithoutASearchUsesThePlainQuery(t *testing.T) {
	store := &fakeStore{}
	svc := newTestService(t, store)
	workspace := tenant.Tenant{ID: uuid.New()}
	page, err := ParsePage(workspace, Filter{}, 2, "")
	require.NoError(t, err)

	_, err = svc.List(context.Background(), workspace, Filter{}, page)
	require.NoError(t, err)
	require.Len(t, store.listAll, 1)
	assert.False(t, store.listAll[0].HasCursor)
	assert.Empty(t, store.listFiltered)
}

func TestListReverseUsesTheReverseQuery(t *testing.T) {
	store := &fakeStore{}
	svc := newTestService(t, store)
	workspace := tenant.Tenant{ID: uuid.New()}
	page, err := ParsePage(workspace, Filter{}, 2, "")
	require.NoError(t, err)
	page.Cursor, page.Reverse = []string{"priority"}, true

	_, err = svc.List(context.Background(), workspace, Filter{}, page)
	require.NoError(t, err)
	require.Len(t, store.listAllReverse, 1)
	assert.True(t, store.listAllReverse[0].HasCursor)
	assert.Equal(t, "priority", store.listAllReverse[0].BeforeSetRef)
	assert.Empty(t, store.listAll)
}

func TestListRejectsAnInvalidSearch(t *testing.T) {
	svc := newTestService(t, &fakeStore{})
	workspace := tenant.Tenant{ID: uuid.New()}
	page, err := ParsePage(workspace, Filter{}, 2, "")
	require.NoError(t, err)

	_, err = svc.List(context.Background(), workspace, Filter{Search: stringPtr("a")}, page)
	require.ErrorIs(t, err, api.ErrInvalidRequest)
}

func TestListMembersResolvesTheSetThenMapsTheFilters(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	setID := uuid.New()
	store := &fakeStore{
		set:        db.RecipientSet{ID: setID, TenantID: workspace.ID, SetRef: "priority"},
		memberRows: []db.RecipientSetMember{{RecipientSetID: setID, EmailAddress: "a@example.com"}},
	}
	svc := newTestService(t, store)
	from := time.Date(2026, 7, 1, 10, 0, 0, 0, time.FixedZone("offset", 2*60*60))
	to := from.Add(time.Hour)
	filter := MemberFilter{Search: stringPtr("example"), AddedFrom: &from, AddedTo: &to}
	page, err := ParseMemberPage(workspace, "priority", filter, 2, "")
	require.NoError(t, err)

	rows, err := svc.ListMembers(context.Background(), workspace, "priority", filter, page)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	require.Len(t, store.memberFiltered, 1)
	params := store.memberFiltered[0]
	assert.Equal(t, setID, params.RecipientSetID)
	assert.Equal(t, "%example%", *params.SearchPattern)
	assert.Equal(t, from.UTC(), params.AddedFrom.Time)
	assert.Equal(t, to.UTC(), params.AddedTo.Time)
	assert.False(t, params.HasCursor)
}

func TestListMembersWithoutFiltersUsesThePlainQuery(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	store := &fakeStore{set: db.RecipientSet{ID: uuid.New(), TenantID: workspace.ID, SetRef: "priority"}}
	svc := newTestService(t, store)
	page, err := ParseMemberPage(workspace, "priority", MemberFilter{}, 2, "")
	require.NoError(t, err)
	page.Cursor, page.Reverse = []string{"a@example.com"}, true

	_, err = svc.ListMembers(context.Background(), workspace, "priority", MemberFilter{}, page)
	require.NoError(t, err)
	require.Len(t, store.memberAllReverse, 1)
	assert.Equal(t, "a@example.com", store.memberAllReverse[0].BeforeEmailAddress)
	assert.Empty(t, store.memberFiltered)
	assert.Empty(t, store.memberFilteredReverse)
}

func TestListMembersOnAMissingSetIsNotFound(t *testing.T) {
	svc := newTestService(t, &fakeStore{setErr: pgx.ErrNoRows})
	workspace := tenant.Tenant{ID: uuid.New()}
	page, err := ParseMemberPage(workspace, "priority", MemberFilter{}, 2, "")
	require.NoError(t, err)

	_, err = svc.ListMembers(context.Background(), workspace, "priority", MemberFilter{}, page)
	require.ErrorIs(t, err, ErrNotFound)
}
