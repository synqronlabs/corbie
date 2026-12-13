// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package domain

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

// Filter narrows a domain list. A nil field does not filter.
type Filter struct {
	Search         *string
	Status         *string
	SPFVerified    *bool
	DKIMVerified   *bool
	DMARCVerified  *bool
	SendingEnabled *bool
}

// pageKey binds a list's page tokens to the workspace and the filter they were issued for.
func (f Filter) pageKey(t tenant.Tenant) string {
	values := url.Values{}
	setText(values, "q", f.Search)
	setText(values, "status", f.Status)
	setBool(values, "spf_verified", f.SPFVerified)
	setBool(values, "dkim_verified", f.DKIMVerified)
	setBool(values, "dmarc_verified", f.DMARCVerified)
	setBool(values, "sending_enabled", f.SendingEnabled)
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

// ParsePage reads a domain list's page for the workspace and filter.
func ParsePage(t tenant.Tenant, f Filter, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, f.pageKey(t), 2, false)
}

// List returns one page of the workspace's domains in name order, page.Limit rows, for
// api.Paginate; the cursor is the name and the ID. Search is a q parameter, turned into a pattern
// here.
func (s *Service) List(ctx context.Context, t tenant.Tenant, f Filter, page api.Page) ([]db.Domain, error) {
	params := db.ListFilteredDomainsByTenantParams{
		TenantID: t.ID, Status: f.Status, SpfVerified: f.SPFVerified, DkimVerified: f.DKIMVerified,
		DmarcVerified: f.DMARCVerified, SendingEnabled: f.SendingEnabled, Limit: page.Limit(),
	}
	if f.Search != nil {
		pattern, err := api.SearchPattern(*f.Search)
		if err != nil {
			return nil, err
		}
		params.SearchPattern = pattern
	}
	if page.HasCursor() {
		afterID, err := uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterDomainName, params.AfterID = true, page.Cursor[0], afterID
	}
	domains, err := s.store.ListFilteredDomainsByTenant(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("domain: list: %w", err)
	}
	return domains, nil
}
