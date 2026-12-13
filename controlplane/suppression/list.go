// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package suppression

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// globalPageKey binds the platform list's page tokens to that list.
const globalPageKey = "platform-global-suppressions"

// Filter narrows a tenant suppression list. A nil field does not filter.
type Filter struct {
	Search *string
	Reason *string
}

// pageKey binds a tenant list's page tokens to the workspace and the filter they were issued for.
func (f Filter) pageKey(t tenant.Tenant) string {
	values := url.Values{}
	if f.Search != nil {
		values.Set("q", *f.Search)
	}
	if f.Reason != nil {
		values.Set("reason", *f.Reason)
	}
	return t.ID.String() + "?" + values.Encode()
}

// ParseTenantPage reads a tenant suppression list's page for the workspace and filter. The list is
// navigable: it answers previous and last tokens as well as the next one.
func ParseTenantPage(t tenant.Tenant, f Filter, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, f.pageKey(t), 2, true)
}

// ParseGlobalPage reads the platform suppression list's page.
func ParseGlobalPage(size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, globalPageKey, 2, false)
}

// ListTenant returns one page of the workspace's suppressions in addition-time order, newest first:
// page.Limit rows, for api.Paginate. The cursor is the addition time and the address.
func (s *Service) ListTenant(ctx context.Context, t tenant.Tenant, f Filter, page api.Page) ([]db.TenantSuppressionList, error) {
	search, reason, err := listFilter(f)
	if err != nil {
		return nil, err
	}
	cursor, err := cursorTime(page)
	if err != nil {
		return nil, err
	}
	var rows []db.TenantSuppressionList
	if search == nil && reason == nil {
		rows, err = s.listTenant(ctx, t, page, cursor)
	} else {
		rows, err = s.listFilteredTenant(ctx, t, search, reason, page, cursor)
	}
	if err != nil {
		return nil, fmt.Errorf("suppression: list: %w", err)
	}
	return rows, nil
}

// listTenant reads a page of the unfiltered list, forwards or backwards.
func (s *Service) listTenant(ctx context.Context, t tenant.Tenant, page api.Page, cursor pgtype.Timestamptz) ([]db.TenantSuppressionList, error) {
	if page.Reverse {
		return s.store.ListTenantSuppressionsReverse(ctx, db.ListTenantSuppressionsReverseParams{
			TenantID: t.ID, HasCursor: page.HasCursor(),
			BeforeAddedAt: cursor, BeforeEmailAddress: cursorEmail(page), Limit: page.Limit(),
		})
	}
	return s.store.ListTenantSuppressions(ctx, db.ListTenantSuppressionsParams{
		TenantID: t.ID, HasCursor: page.HasCursor(),
		AfterAddedAt: cursor, AfterEmailAddress: cursorEmail(page), Limit: page.Limit(),
	})
}

// listFilteredTenant reads a page of the list narrowed by search and reason, forwards or backwards.
func (s *Service) listFilteredTenant(ctx context.Context, t tenant.Tenant, search, reason *string, page api.Page, cursor pgtype.Timestamptz) ([]db.TenantSuppressionList, error) {
	if page.Reverse {
		return s.store.ListFilteredTenantSuppressionsReverse(ctx, db.ListFilteredTenantSuppressionsReverseParams{
			TenantID: t.ID, SearchPattern: search, Reason: reason, HasCursor: page.HasCursor(),
			BeforeAddedAt: cursor, BeforeEmailAddress: cursorEmail(page), Limit: page.Limit(),
		})
	}
	return s.store.ListFilteredTenantSuppressions(ctx, db.ListFilteredTenantSuppressionsParams{
		TenantID: t.ID, SearchPattern: search, Reason: reason, HasCursor: page.HasCursor(),
		AfterAddedAt: cursor, AfterEmailAddress: cursorEmail(page), Limit: page.Limit(),
	})
}

// ListGlobal returns one page of the platform's suppressions in addition-time order, newest first:
// page.Limit rows, for api.Paginate. The cursor is the addition time and the address.
func (s *Service) ListGlobal(ctx context.Context, page api.Page) ([]db.GlobalSuppressionList, error) {
	cursor, err := cursorTime(page)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.ListGlobalSuppressions(ctx, db.ListGlobalSuppressionsParams{
		HasCursor:    page.HasCursor(),
		AfterAddedAt: cursor, AfterEmailAddress: cursorEmail(page), Limit: page.Limit(),
	})
	if err != nil {
		return nil, fmt.Errorf("suppression: list global: %w", err)
	}
	return rows, nil
}

// Cursor is a tenant suppression's place in the list.
func Cursor(row db.TenantSuppressionList) []string {
	return []string{row.AddedAt.Time.UTC().Format(time.RFC3339Nano), row.EmailAddress}
}

// GlobalCursor is a global suppression's place in the list.
func GlobalCursor(row db.GlobalSuppressionList) []string {
	return []string{row.AddedAt.Time.UTC().Format(time.RFC3339Nano), row.EmailAddress}
}

// listFilter turns the API's query values into the pattern and reason the queries take. A blank
// search is no filter; a query outside the contract's bounds is a bad request, as the list
// declares one rather than a validation failure of a body.
func listFilter(f Filter) (*string, *string, error) {
	var search *string
	if f.Search != nil {
		pattern, err := api.SearchPattern(*f.Search)
		if err != nil {
			return nil, nil, ErrInvalidSearch
		}
		search = pattern
	}
	return search, f.Reason, nil
}

// cursorTime reads a page's addition-time cursor. A token whose cursor is not a timestamp is not
// one this list issued.
func cursorTime(page api.Page) (pgtype.Timestamptz, error) {
	if !page.HasCursor() {
		return pgtype.Timestamptz{}, nil
	}
	if len(page.Cursor) < 2 {
		return pgtype.Timestamptz{}, api.ErrInvalidPageToken
	}
	added, err := time.Parse(time.RFC3339Nano, page.Cursor[0])
	if err != nil {
		return pgtype.Timestamptz{}, api.ErrInvalidPageToken
	}
	return pgtype.Timestamptz{Time: added, Valid: true}, nil
}

// cursorEmail reads a page's address cursor, which is empty when the page starts at either end.
func cursorEmail(page api.Page) string {
	if len(page.Cursor) < 2 {
		return ""
	}
	return page.Cursor[1]
}
