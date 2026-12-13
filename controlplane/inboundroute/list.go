// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package inboundroute

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	"uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Filter narrows an inbound-route list. A nil field does not filter.
type Filter struct {
	Search        *string
	MTAListenerID *uuid.UUID
	DomainName    *string
	IsVerified    *bool
}

// pageKey binds a list's page tokens to the workspace and the filter they were issued for.
func (f Filter) pageKey(t tenant.Tenant) string {
	values := url.Values{}
	setText(values, "q", f.Search)
	if f.MTAListenerID != nil {
		values.Set("mta_listener_id", f.MTAListenerID.String())
	}
	setText(values, "domain_name", f.DomainName)
	setBool(values, "is_verified", f.IsVerified)
	return t.ID.String() + "?" + values.Encode()
}

func setText(values url.Values, key string, value *string) {
	if value != nil {
		values.Set(key, *value)
	}
}

func setBool(values url.Values, key string, value *bool) {
	if value != nil {
		values.Set(key, strconv.FormatBool(*value))
	}
}

// ParsePage reads an inbound-route list's page for the workspace and filter.
func ParsePage(t tenant.Tenant, f Filter, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, f.pageKey(t), 2, false)
}

// List returns one page of the workspace's inbound routes in case-insensitive domain order,
// page.Limit rows, for api.Paginate; the cursor is the domain name and the ID. Filters are combined
// with AND, and search is a q parameter turned into a pattern here.
func (s *Service) List(ctx context.Context, t tenant.Tenant, f Filter, page api.Page) ([]db.InboundRoute, error) {
	afterDomainName, afterID, err := cursor(page)
	if err != nil {
		return nil, err
	}
	if !f.active() {
		return s.list(ctx, db.ListInboundRoutesByTenantParams{
			TenantID: t.ID, HasCursor: page.HasCursor(), AfterDomainName: afterDomainName, AfterID: afterID, Limit: page.Limit(),
		})
	}
	params := db.ListFilteredInboundRoutesByTenantParams{
		TenantID: t.ID, MtaListenerID: api.PgUUID(f.MTAListenerID), DomainName: f.DomainName, IsVerified: f.IsVerified,
		HasCursor: page.HasCursor(), AfterDomainName: afterDomainName, AfterID: afterID, Limit: page.Limit(),
	}
	if f.Search != nil {
		pattern, err := api.SearchPattern(*f.Search)
		if err != nil {
			return nil, err
		}
		params.SearchPattern = pattern
	}
	return s.listFiltered(ctx, params)
}

// cursor is the row a page continues after: its domain name and ID, or nothing when the page starts
// at either end. A token whose ID is not a UUID is one this list could not have issued.
func cursor(page api.Page) (string, uuid.UUID, error) {
	if !page.HasCursor() {
		return "", uuid.Nil(), nil
	}
	id, err := uuid.Parse(page.Cursor[1])
	if err != nil {
		return "", uuid.Nil(), api.ErrInvalidPageToken
	}
	return page.Cursor[0], id, nil
}

// active reports whether the filter narrows the list.
func (f Filter) active() bool {
	return f.Search != nil || f.MTAListenerID != nil || f.DomainName != nil || f.IsVerified != nil
}

func (s *Service) list(ctx context.Context, params db.ListInboundRoutesByTenantParams) ([]db.InboundRoute, error) {
	rows, err := s.store.ListInboundRoutesByTenant(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("inboundroute: list: %w", err)
	}
	return rows, nil
}

func (s *Service) listFiltered(ctx context.Context, params db.ListFilteredInboundRoutesByTenantParams) ([]db.InboundRoute, error) {
	rows, err := s.store.ListFilteredInboundRoutesByTenant(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("inboundroute: list: %w", err)
	}
	return rows, nil
}
