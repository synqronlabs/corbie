// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Filter narrows a recipient-set list. A nil field does not filter.
type Filter struct {
	Search *string
}

// pageKey binds a list's page tokens to the workspace and the filter they were issued for.
func (f Filter) pageKey(t tenant.Tenant) string {
	values := url.Values{}
	setText(values, "q", f.Search)
	return t.ID.String() + "?" + values.Encode()
}

// ParsePage reads a recipient-set list's page for the workspace and filter. The list is navigable:
// the contract declares its previous- and last-page tokens.
func ParsePage(t tenant.Tenant, f Filter, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, f.pageKey(t), 1, true)
}

// List returns one page of the workspace's sets in set-reference order, page.Limit rows, for
// api.Paginate; the cursor is the set reference.
func (s *Service) List(ctx context.Context, t tenant.Tenant, f Filter, page api.Page) ([]db.RecipientSet, error) {
	pattern, err := searchPattern(f.Search)
	if err != nil {
		return nil, err
	}
	return s.querySets(ctx, t.ID, pattern, page)
}

// querySets runs the list query the filter and direction choose.
func (s *Service) querySets(ctx context.Context, tenantID uuid.UUID, pattern *string, page api.Page) ([]db.RecipientSet, error) {
	hasCursor, cursor := page.HasCursor(), pageCursor(page)
	var (
		rows []db.RecipientSet
		err  error
	)
	switch {
	case pattern != nil && page.Reverse:
		rows, err = s.store.ListFilteredRecipientSetsByTenantReverse(ctx, db.ListFilteredRecipientSetsByTenantReverseParams{
			TenantID: tenantID, SearchPattern: *pattern, HasCursor: hasCursor, BeforeSetRef: cursor, Limit: page.Limit(),
		})
	case pattern != nil:
		rows, err = s.store.ListFilteredRecipientSetsByTenant(ctx, db.ListFilteredRecipientSetsByTenantParams{
			TenantID: tenantID, SearchPattern: *pattern, HasCursor: hasCursor, AfterSetRef: cursor, Limit: page.Limit(),
		})
	case page.Reverse:
		rows, err = s.store.ListRecipientSetsByTenantReverse(ctx, db.ListRecipientSetsByTenantReverseParams{
			TenantID: tenantID, HasCursor: hasCursor, BeforeSetRef: cursor, Limit: page.Limit(),
		})
	default:
		rows, err = s.store.ListRecipientSetsByTenant(ctx, db.ListRecipientSetsByTenantParams{
			TenantID: tenantID, HasCursor: hasCursor, AfterSetRef: cursor, Limit: page.Limit(),
		})
	}
	if err != nil {
		return nil, fmt.Errorf("recipientset: list: %w", err)
	}
	return rows, nil
}

// MemberFilter narrows a set's member list. A nil field does not filter.
type MemberFilter struct {
	Search    *string
	AddedFrom *time.Time
	AddedTo   *time.Time
}

// active reports whether the filter narrows the list.
func (f MemberFilter) active() bool {
	return f.Search != nil || f.AddedFrom != nil || f.AddedTo != nil
}

// pageKey binds a member list's page tokens to the workspace, the set, and the filter.
func (f MemberFilter) pageKey(t tenant.Tenant, ref string) string {
	values := url.Values{}
	setText(values, "q", f.Search)
	setTime(values, "added_from", f.AddedFrom)
	setTime(values, "added_to", f.AddedTo)
	return t.ID.String() + "/" + ref + "?" + values.Encode()
}

// ParseMemberPage reads a member list's page for the workspace, set, and filter.
func ParseMemberPage(t tenant.Tenant, ref string, f MemberFilter, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, f.pageKey(t, ref), 1, true)
}

// ListMembers returns one page of a set's members in address order, page.Limit rows, for
// api.Paginate; the cursor is the email address. A set the workspace does not have is not found.
func (s *Service) ListMembers(ctx context.Context, t tenant.Tenant, ref string, f MemberFilter, page api.Page) ([]db.RecipientSetMember, error) {
	set, err := s.Get(ctx, t, ref)
	if err != nil {
		return nil, err
	}
	pattern, err := searchPattern(f.Search)
	if err != nil {
		return nil, err
	}
	return s.queryMembers(ctx, set.ID, pattern, f, page)
}

// queryMembers runs the member list query the filter and direction choose.
func (s *Service) queryMembers(ctx context.Context, recipientSetID uuid.UUID, pattern *string, f MemberFilter, page api.Page) ([]db.RecipientSetMember, error) {
	hasCursor, cursor := page.HasCursor(), pageCursor(page)
	var (
		rows []db.RecipientSetMember
		err  error
	)
	switch {
	case f.active() && page.Reverse:
		rows, err = s.store.ListFilteredRecipientSetMembersReverse(ctx, db.ListFilteredRecipientSetMembersReverseParams{
			RecipientSetID: recipientSetID, SearchPattern: pattern, AddedFrom: api.PgTimestamp(f.AddedFrom),
			AddedTo: api.PgTimestamp(f.AddedTo), HasCursor: hasCursor, BeforeEmailAddress: cursor, Limit: page.Limit(),
		})
	case f.active():
		rows, err = s.store.ListFilteredRecipientSetMembers(ctx, db.ListFilteredRecipientSetMembersParams{
			RecipientSetID: recipientSetID, SearchPattern: pattern, AddedFrom: api.PgTimestamp(f.AddedFrom),
			AddedTo: api.PgTimestamp(f.AddedTo), HasCursor: hasCursor, AfterEmailAddress: cursor, Limit: page.Limit(),
		})
	case page.Reverse:
		rows, err = s.store.ListRecipientSetMembersReverse(ctx, db.ListRecipientSetMembersReverseParams{
			RecipientSetID: recipientSetID, HasCursor: hasCursor, BeforeEmailAddress: cursor, Limit: page.Limit(),
		})
	default:
		rows, err = s.store.ListRecipientSetMembers(ctx, db.ListRecipientSetMembersParams{
			RecipientSetID: recipientSetID, HasCursor: hasCursor, AfterEmailAddress: cursor, Limit: page.Limit(),
		})
	}
	if err != nil {
		return nil, fmt.Errorf("recipientset: list members: %w", err)
	}
	return rows, nil
}

// searchPattern turns a list's q parameter into the LIKE pattern its query matches with.
func searchPattern(query *string) (*string, error) {
	if query == nil {
		return nil, nil
	}
	return api.SearchPattern(*query)
}

// pageCursor is a page's first cursor value; a page without one starts at an end.
func pageCursor(page api.Page) string {
	if !page.HasCursor() {
		return ""
	}
	return page.Cursor[0]
}

func setText(values url.Values, key string, value *string) {
	if value != nil {
		values.Set(key, *value)
	}
}

func setTime(values url.Values, key string, value *time.Time) {
	if value != nil {
		values.Set(key, value.Format(time.RFC3339Nano))
	}
}
