// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"context"
	"fmt"

	"uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// ParsePage reads a storage integration list's page for the workspace. The list is navigable, so it
// accepts the previous- and last-page tokens it issues.
func ParsePage(t tenant.Tenant, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, "storage-integrations/"+t.ID.String(), 2, true)
}

// List returns one page of the workspace's storage integrations in display-name order, page.Limit
// rows, for api.Paginate; the cursor is the name and the ID.
func (s *Service) List(ctx context.Context, t tenant.Tenant, page api.Page) ([]db.StorageIntegration, error) {
	rows, err := s.list(ctx, t, page)
	if err != nil {
		return nil, fmt.Errorf("storage: list: %w", err)
	}
	return rows, nil
}

// list reads the page in the direction its token names: forward from its cursor, or backward from
// the end for a previous- or last-page token.
func (s *Service) list(ctx context.Context, t tenant.Tenant, page api.Page) ([]db.StorageIntegration, error) {
	if page.Reverse {
		return s.listReverse(ctx, t, page)
	}
	params := db.ListStorageIntegrationsByTenantParams{TenantID: t.ID, Limit: page.Limit()}
	if page.HasCursor() {
		afterID, err := uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterDisplayName, params.AfterID = true, page.Cursor[0], afterID
	}
	return s.store.ListStorageIntegrationsByTenant(ctx, params)
}

// listReverse reads the page ending at its cursor, in descending order for api.Paginate to restore.
func (s *Service) listReverse(ctx context.Context, t tenant.Tenant, page api.Page) ([]db.StorageIntegration, error) {
	params := db.ListStorageIntegrationsByTenantReverseParams{TenantID: t.ID, Limit: page.Limit()}
	if page.HasCursor() {
		beforeID, err := uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.BeforeDisplayName, params.BeforeID = true, page.Cursor[0], beforeID
	}
	return s.store.ListStorageIntegrationsByTenantReverse(ctx, params)
}
