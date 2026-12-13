// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package listener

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

// Filter narrows a listener list. A nil field does not filter.
type Filter struct {
	Search         *string
	ListenerType   *string
	StreamType     *string
	RspamdScanning *bool
}

// pageKey binds a list's page tokens to the workspace and the filter they were issued for.
func (f Filter) pageKey(t tenant.Tenant) string {
	values := url.Values{}
	setText(values, "q", f.Search)
	setText(values, "listener_type", f.ListenerType)
	setText(values, "stream_type", f.StreamType)
	setBool(values, "rspamd_scanning_enabled", f.RspamdScanning)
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

// ParsePage reads a listener list's page for the workspace and filter.
func ParsePage(t tenant.Tenant, f Filter, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, f.pageKey(t), 2, false)
}

// List returns one page of the workspace's listeners in display-name order, page.Limit rows, for
// api.Paginate; the cursor is the name and the ID.
func (s *Service) List(ctx context.Context, t tenant.Tenant, f Filter, page api.Page) ([]db.Listener, error) {
	if !f.active() {
		params := db.ListListenersByTenantParams{TenantID: t.ID, Limit: page.Limit()}
		if page.HasCursor() {
			afterID, err := uuid.Parse(page.Cursor[1])
			if err != nil {
				return nil, api.ErrInvalidPageToken
			}
			params.HasCursor, params.AfterDisplayName, params.AfterID = true, page.Cursor[0], afterID
		}
		rows, err := s.store.ListListenersByTenant(ctx, params)
		if err != nil {
			return nil, fmt.Errorf("listener: list: %w", err)
		}
		return rows, nil
	}
	params := db.ListFilteredListenersByTenantParams{
		TenantID: t.ID, ListenerType: f.ListenerType, StreamType: f.StreamType,
		RspamdScanningEnabled: f.RspamdScanning, Limit: page.Limit(),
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
		params.HasCursor, params.AfterDisplayName, params.AfterID = true, page.Cursor[0], afterID
	}
	rows, err := s.store.ListFilteredListenersByTenant(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("listener: list: %w", err)
	}
	return rows, nil
}

// active reports whether the filter narrows the list.
func (f Filter) active() bool {
	return f.Search != nil || f.ListenerType != nil || f.StreamType != nil || f.RspamdScanning != nil
}
