// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"context"
	"fmt"

	"uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// ParsePage reads a relay list's page for the workspace. The list has no filters, so the workspace
// is its page key, and it is navigable: the caller may page back and jump to the end.
func ParsePage(t tenant.Tenant, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, t.ID.String(), 2, true)
}

// List returns one page of the workspace's relays in display-name order, page.Limit rows, for
// api.Paginate; the cursor is the display name and the ID.
func (s *Service) List(ctx context.Context, t tenant.Tenant, page api.Page) ([]db.SmtpRelay, error) {
	afterID, err := cursorID(page)
	if err != nil {
		return nil, err
	}
	if page.Reverse {
		return s.listReverse(ctx, t, page, afterID)
	}
	rows, err := s.store.ListSMTPRelaysByTenant(ctx, db.ListSMTPRelaysByTenantParams{
		TenantID: t.ID, HasCursor: page.HasCursor(), AfterDisplayName: cursorValue(page, 0),
		AfterID: afterID, Limit: page.Limit(),
	})
	if err != nil {
		return nil, fmt.Errorf("relay: list: %w", err)
	}
	return rows, nil
}

func (s *Service) listReverse(ctx context.Context, t tenant.Tenant, page api.Page, beforeID uuid.UUID) ([]db.SmtpRelay, error) {
	rows, err := s.store.ListSMTPRelaysByTenantReverse(ctx, db.ListSMTPRelaysByTenantReverseParams{
		TenantID: t.ID, HasCursor: page.HasCursor(), BeforeDisplayName: cursorValue(page, 0),
		BeforeID: beforeID, Limit: page.Limit(),
	})
	if err != nil {
		return nil, fmt.Errorf("relay: list: %w", err)
	}
	return rows, nil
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

// cursorValue is one value of a page's cursor, empty when the page starts at either end.
func cursorValue(page api.Page, i int) string {
	if i < len(page.Cursor) {
		return page.Cursor[i]
	}
	return ""
}
