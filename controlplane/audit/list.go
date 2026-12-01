package audit

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// The prefixes that bind each list's page tokens to that list, so a token from one list cannot
// page another.
const (
	auditPagePrefix   = "audit/"
	inboundPagePrefix = "inbound-outcomes/"
	poolPagePrefix    = "dedicated-ippools/"
	searchPagePrefix  = "resource-search/"
)

// Filter narrows an audit log list. A nil field does not filter, and Search is the q parameter
// before validation turns it into a search pattern.
type Filter struct {
	Search       *string
	ActorKind    *string
	ActorID      *string
	Action       *string
	ResourceType *string
	Status       *string
	CreatedFrom  *time.Time
	CreatedTo    *time.Time
}

// pageKey binds an audit list's page tokens to the workspace and the filter they were issued for.
func (f Filter) pageKey(t tenant.Tenant) string {
	values := url.Values{}
	setText(values, "q", f.Search)
	setText(values, "actor_kind", f.ActorKind)
	setText(values, "actor_id", f.ActorID)
	setText(values, "action", f.Action)
	setText(values, "resource_type", f.ResourceType)
	setText(values, "status", f.Status)
	setTime(values, "created_from", f.CreatedFrom)
	setTime(values, "created_to", f.CreatedTo)
	return auditPagePrefix + t.ID.String() + "?" + values.Encode()
}

func setText(values url.Values, key string, value *string) {
	if value != nil {
		values.Set(key, *value)
	}
}

func setTime(values url.Values, key string, value *time.Time) {
	if value != nil {
		values.Set(key, value.UTC().Format(time.RFC3339Nano))
	}
}

// parseAuditPage reads an audit list's page for the workspace and filter. The list is navigable:
// it answers previous and last tokens as well as the next one.
func parseAuditPage(t tenant.Tenant, f Filter, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, f.pageKey(t), 2, true)
}

// parseInboundPage reads an inbound routing outcome list's page for the workspace and listener. A
// nil listener is no filter.
func parseInboundPage(t tenant.Tenant, listenerID *uuid.UUID, size int, token string) (api.Page, error) {
	id := uuid.Nil
	if listenerID != nil {
		id = *listenerID
	}
	return api.ParsePage(size, token, inboundPagePrefix+t.ID.String()+"?listener_id="+id.String(), 2, false)
}

// parsePoolPage reads a dedicated IP pool list's page for the workspace.
func parsePoolPage(t tenant.Tenant, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, poolPagePrefix+t.ID.String(), 2, false)
}

// parseSearchPage reads a resource search's page for the workspace, query, and allow-listed types.
// types is already sorted, so the same request always binds the same tokens.
func parseSearchPage(t tenant.Tenant, query string, types []string, size int, token string) (api.Page, error) {
	key := searchPagePrefix + t.ID.String() + "?q=" + strings.ToLower(query) + "&types=" + strings.Join(types, ",")
	return api.ParsePage(size, token, key, 4, false)
}

// auditPosition is an audit row's place in the list: its creation time and ID.
type auditPosition struct {
	createdAt pgtype.Timestamptz
	id        uuid.UUID
}

// parseAuditPosition reads a page's audit cursor. A token whose values are not this list's sort key
// is not one this list issued.
func parseAuditPosition(page api.Page) (auditPosition, error) {
	if !page.HasCursor() {
		return auditPosition{}, nil
	}
	if len(page.Cursor) < 2 {
		return auditPosition{}, api.ErrInvalidPageToken
	}
	createdAt, err := time.Parse(time.RFC3339Nano, page.Cursor[0])
	if err != nil {
		return auditPosition{}, api.ErrInvalidPageToken
	}
	id, err := uuid.Parse(page.Cursor[1])
	if err != nil {
		return auditPosition{}, api.ErrInvalidPageToken
	}
	return auditPosition{createdAt: pgtype.Timestamptz{Time: createdAt, Valid: true}, id: id}, nil
}

// auditRowCursor is an audit row's sort key: its creation time and ID.
func auditRowCursor(row db.AuditLog) []string {
	return []string{row.CreatedAt.Time.UTC().Format(time.RFC3339Nano), row.ID.String()}
}

// parseOutcomeCursor reads an inbound routing outcome list's cursor: the creation time and ID the
// page continues before. Both are null when the page starts at the newest row.
func parseOutcomeCursor(page api.Page) (pgtype.Timestamptz, pgtype.UUID, error) {
	if !page.HasCursor() {
		return pgtype.Timestamptz{}, pgtype.UUID{}, nil
	}
	if len(page.Cursor) < 2 {
		return pgtype.Timestamptz{}, pgtype.UUID{}, api.ErrInvalidPageToken
	}
	createdAt, err := time.Parse(time.RFC3339Nano, page.Cursor[0])
	if err != nil {
		return pgtype.Timestamptz{}, pgtype.UUID{}, api.ErrInvalidPageToken
	}
	id, err := uuid.Parse(page.Cursor[1])
	if err != nil {
		return pgtype.Timestamptz{}, pgtype.UUID{}, api.ErrInvalidPageToken
	}
	return pgtype.Timestamptz{Time: createdAt, Valid: true}, pgtype.UUID{Bytes: id, Valid: true}, nil
}

// outcomeRowCursor is an inbound routing outcome's sort key: its creation time and ID.
func outcomeRowCursor(row db.MtaRecipientOutcome) []string {
	return []string{row.CreatedAt.UTC().Format(time.RFC3339Nano), row.ID.String()}
}

// parsePoolCursor reads a dedicated IP pool list's cursor: the pool name and ID the page continues
// after.
func parsePoolCursor(page api.Page) (string, uuid.UUID, error) {
	if !page.HasCursor() {
		return "", uuid.Nil, nil
	}
	if len(page.Cursor) < 2 {
		return "", uuid.Nil, api.ErrInvalidPageToken
	}
	id, err := uuid.Parse(page.Cursor[1])
	if err != nil {
		return "", uuid.Nil, api.ErrInvalidPageToken
	}
	return page.Cursor[0], id, nil
}

// poolRowCursor is a dedicated IP pool's sort key: its name and ID.
func poolRowCursor(row db.ListDedicatedIPPoolsByTenantRow) []string {
	return []string{row.Name, row.ID.String()}
}

// searchPosition is a search result's place in the list: its relevance rank and tie-breakers.
type searchPosition struct {
	relevance    int32
	label        string
	resourceType string
	resourceID   string
}

// parseSearchCursor reads a resource search's cursor, or a zero position when the page starts at
// the best match.
func parseSearchCursor(page api.Page) (searchPosition, error) {
	if !page.HasCursor() {
		return searchPosition{}, nil
	}
	if len(page.Cursor) < 4 {
		return searchPosition{}, api.ErrInvalidPageToken
	}
	rank, err := strconv.ParseInt(page.Cursor[0], 10, 32)
	if err != nil {
		return searchPosition{}, api.ErrInvalidPageToken
	}
	return searchPosition{
		relevance:    int32(rank), // #nosec G115 -- parsed into 32 bits above
		label:        page.Cursor[1],
		resourceType: page.Cursor[2],
		resourceID:   page.Cursor[3],
	}, nil
}

// searchRowCursor is a search result's sort key: its relevance rank, sort label, type, and ID.
func searchRowCursor(row db.SearchTenantResourcesRow) []string {
	return []string{strconv.Itoa(int(row.Relevance)), row.SortLabel, row.ResourceType, row.ResourceID}
}
