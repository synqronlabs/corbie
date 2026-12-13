// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package forwarding

import (
	"context"
	"fmt"

	"uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// ParsePage reads a destination list's page for the workspace. The list has no filters, so the
// workspace is its page key, and it is navigable: the caller may page back and jump to the end.
func ParsePage(t tenant.Tenant, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, t.Slug, 2, true)
}

// List returns one page of the workspace's destinations in reference order, page.Limit rows, for
// api.Paginate; the cursor is the reference and the ID.
func (s *Service) List(ctx context.Context, t tenant.Tenant, page api.Page) ([]Destination, error) {
	afterID, err := cursorID(page)
	if err != nil {
		return nil, err
	}
	if page.Reverse {
		return s.listReverse(ctx, t, page, afterID)
	}
	rows, err := s.store.ListSMTPForwardDestinationsByTenant(ctx, db.ListSMTPForwardDestinationsByTenantParams{
		TenantID: t.ID, HasCursor: page.HasCursor(), AfterDestinationRef: cursorValue(page),
		AfterID: afterID, Limit: page.Limit(),
	})
	if err != nil {
		return nil, fmt.Errorf("forwarding: list: %w", err)
	}
	out := make([]Destination, len(rows))
	for i, row := range rows {
		out[i] = fromListRow(row)
	}
	return out, nil
}

func (s *Service) listReverse(ctx context.Context, t tenant.Tenant, page api.Page, beforeID uuid.UUID) ([]Destination, error) {
	rows, err := s.store.ListSMTPForwardDestinationsByTenantReverse(ctx, db.ListSMTPForwardDestinationsByTenantReverseParams{
		TenantID: t.ID, HasCursor: page.HasCursor(), BeforeDestinationRef: cursorValue(page),
		BeforeID: beforeID, Limit: page.Limit(),
	})
	if err != nil {
		return nil, fmt.Errorf("forwarding: list: %w", err)
	}
	out := make([]Destination, len(rows))
	for i, row := range rows {
		out[i] = fromReverseRow(row)
	}
	return out, nil
}

// cursorID is the ID part of a page's cursor.
func cursorID(page api.Page) (uuid.UUID, error) {
	if !page.HasCursor() {
		return uuid.Nil(), nil
	}
	id, err := uuid.Parse(page.Cursor[1])
	if err != nil {
		return uuid.Nil(), api.ErrInvalidPageToken
	}
	return id, nil
}

// cursorValue is the reference part of a page's cursor, empty when the page starts at an end.
func cursorValue(page api.Page) string {
	if page.HasCursor() {
		return page.Cursor[0]
	}
	return ""
}
