// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"fmt"
	"strconv"

	"uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// pageKey binds a revision list's page tokens to the workspace and listener they were issued for.
func pageKey(t tenant.Tenant, listenerID uuid.UUID) string {
	return fmt.Sprintf("%s/%s/script/revisions", t.Slug, listenerID)
}

// ParsePage reads a revision list's page for the workspace and listener. The cursor is the
// revision number, and the list only pages forward.
func ParsePage(t tenant.Tenant, listenerID uuid.UUID, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, pageKey(t, listenerID), 1, false)
}

// Revisions returns one page of the listener's revisions, newest first: page.Limit rows, for
// api.Paginate. The listener is resolved first, so another workspace's listener is a 404 rather
// than an empty page.
func (s *Service) Revisions(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID, page api.Page) ([]db.ListenerScript, error) {
	listener, err := s.get(ctx, t, listenerID)
	if err != nil {
		return nil, err
	}
	before, err := beforeRevision(page)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.ListListenerScriptRevisionsByTenant(ctx, db.ListListenerScriptRevisionsByTenantParams{
		ListenerID: listener.ID, TenantID: t.ID, HasCursor: page.HasCursor(), BeforeRevision: before, Limit: page.Limit(),
	})
	if err != nil {
		return nil, fmt.Errorf("routingscript: list revisions: %w", err)
	}
	return rows, nil
}

// beforeRevision is the revision a page continues before. A token whose value is not a revision
// number is one this list could not have issued.
func beforeRevision(page api.Page) (int32, error) {
	if !page.HasCursor() {
		return 0, nil
	}
	revision, err := strconv.ParseInt(page.Cursor[0], 10, 32)
	if err != nil {
		return 0, api.ErrInvalidPageToken
	}
	return int32(revision), nil
}
