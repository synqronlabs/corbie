package audit

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

func TestAuditPageTokensAreNavigableAndBoundToTheFilter(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	filter := Filter{}
	first, err := parseAuditPage(workspace, filter, 2, "")
	require.NoError(t, err)
	require.False(t, first.HasCursor())

	created := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	rows := []db.AuditLog{
		{ID: uuid.New(), CreatedAt: pgtype.Timestamptz{Time: created, Valid: true}},
		{ID: uuid.New(), CreatedAt: pgtype.Timestamptz{Time: created.Add(-time.Minute), Valid: true}},
		{ID: uuid.New(), CreatedAt: pgtype.Timestamptz{Time: created.Add(-2 * time.Minute), Valid: true}},
	}
	_, tokens, err := api.Paginate(rows, first, auditRowCursor)
	require.NoError(t, err)
	require.NotEmpty(t, tokens.Next)
	require.NotEmpty(t, tokens.Last)
	assert.Empty(t, tokens.Previous, "the first page has no previous page")

	next, err := parseAuditPage(workspace, filter, 2, tokens.Next)
	require.NoError(t, err)
	assert.True(t, next.HasCursor())
	assert.False(t, next.Reverse)

	_, err = parseAuditPage(workspace, filter, 3, tokens.Next)
	require.ErrorIs(t, err, api.ErrInvalidPageToken, "a token is bound to its page size")
	_, err = parseAuditPage(tenant.Tenant{ID: uuid.New()}, filter, 2, tokens.Next)
	require.ErrorIs(t, err, api.ErrInvalidPageToken, "a token is bound to its workspace")
	_, err = parseAuditPage(workspace, Filter{Action: ptr("domain.create")}, 2, tokens.Next)
	require.ErrorIs(t, err, api.ErrInvalidPageToken, "a token is bound to its filter")

	_, secondTokens, err := api.Paginate(rows[1:2], next, auditRowCursor)
	require.NoError(t, err)
	require.NotEmpty(t, secondTokens.Previous)
	previous, err := parseAuditPage(workspace, filter, 2, secondTokens.Previous)
	require.NoError(t, err)
	assert.True(t, previous.Reverse, "a previous token reads backwards")
	assert.True(t, previous.HasCursor())
}

func TestNonNavigablePagesRejectReverseTokens(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	created := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	first, err := parseAuditPage(workspace, Filter{}, 2, "")
	require.NoError(t, err)
	rows := []db.AuditLog{
		{ID: uuid.New(), CreatedAt: pgtype.Timestamptz{Time: created, Valid: true}},
		{ID: uuid.New(), CreatedAt: pgtype.Timestamptz{Time: created.Add(-time.Minute), Valid: true}},
		{ID: uuid.New(), CreatedAt: pgtype.Timestamptz{Time: created.Add(-2 * time.Minute), Valid: true}},
	}
	_, tokens, err := api.Paginate(rows, first, auditRowCursor)
	require.NoError(t, err)
	require.NotEmpty(t, tokens.Next)

	withCursor, err := parseAuditPage(workspace, Filter{}, 2, tokens.Next)
	require.NoError(t, err)
	_, tokens, err = api.Paginate(rows[1:2], withCursor, auditRowCursor)
	require.NoError(t, err)
	require.NotEmpty(t, tokens.Previous)

	_, err = parseInboundPage(workspace, nil, 2, tokens.Previous)
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
	_, err = parsePoolPage(workspace, 2, tokens.Previous)
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
	_, err = parseSearchPage(workspace, "example", []string{"domain"}, 2, tokens.Previous)
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
}

func TestInboundPageTreatsAZeroListenerAsNoFilter(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	created := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	rows := []db.MtaRecipientOutcome{
		{ID: uuid.New(), CreatedAt: created},
		{ID: uuid.New(), CreatedAt: created.Add(-time.Minute)},
		{ID: uuid.New(), CreatedAt: created.Add(-2 * time.Minute)},
	}

	nothing, err := parseInboundPage(workspace, nil, 2, "")
	require.NoError(t, err)
	_, tokens, err := api.Paginate(rows, nothing, outcomeRowCursor)
	require.NoError(t, err)
	require.NotEmpty(t, tokens.Next)

	zero := uuid.Nil
	_, err = parseInboundPage(workspace, &zero, 2, tokens.Next)
	require.NoError(t, err, "a zero listener filters nothing, as no listener does")

	_, err = parseInboundPage(workspace, ptr(uuid.New()), 2, tokens.Next)
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
}

func TestSearchPageBindsTheQueryAndTypes(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	page, err := parseSearchPage(workspace, "Example", []string{"domain", "listener"}, 2, "")
	require.NoError(t, err)

	rows := []db.SearchTenantResourcesRow{
		{ResourceType: "domain", ResourceID: uuid.New().String(), Label: "example.test", Relevance: 0, SortLabel: "example.test"},
		{ResourceType: "domain", ResourceID: uuid.New().String(), Label: "example.org", Relevance: 1, SortLabel: "example.org"},
		{ResourceType: "listener", ResourceID: uuid.New().String(), Label: "Example", Relevance: 2, SortLabel: "example"},
	}
	_, tokens, err := api.Paginate(rows, page, searchRowCursor)
	require.NoError(t, err)
	require.NotEmpty(t, tokens.Next)

	_, err = parseSearchPage(workspace, "example", []string{"domain", "listener"}, 2, tokens.Next)
	require.NoError(t, err, "the query is matched case-insensitively")

	_, err = parseSearchPage(workspace, "different", []string{"domain", "listener"}, 2, tokens.Next)
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
	_, err = parseSearchPage(workspace, "example", []string{"domain"}, 2, tokens.Next)
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
}

func TestCursorsRejectMalformedValues(t *testing.T) {
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	id := uuid.New().String()

	_, err := parseAuditPosition(api.Page{Cursor: []string{"yesterday", id}})
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
	_, err = parseAuditPosition(api.Page{Cursor: []string{now, "not-a-uuid"}})
	require.ErrorIs(t, err, api.ErrInvalidPageToken)

	_, _, err = parseOutcomeCursor(api.Page{Cursor: []string{"yesterday", id}})
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
	_, _, err = parseOutcomeCursor(api.Page{Cursor: []string{now, "not-a-uuid"}})
	require.ErrorIs(t, err, api.ErrInvalidPageToken)

	_, _, err = parsePoolCursor(api.Page{Cursor: []string{"pool", "not-a-uuid"}})
	require.ErrorIs(t, err, api.ErrInvalidPageToken)

	_, err = parseSearchCursor(api.Page{Cursor: []string{"first", "example", "domain", "id"}})
	require.ErrorIs(t, err, api.ErrInvalidPageToken)

	position, err := parseSearchCursor(api.Page{Cursor: []string{"2", "example", "domain", "id"}})
	require.NoError(t, err)
	assert.Equal(t, searchPosition{relevance: 2, label: "example", resourceType: "domain", resourceID: "id"}, position)
}
