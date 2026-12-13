// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"fmt"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// ParsePage reads a webhook endpoint list's page for the workspace. The token is bound to the
// workspace it was issued for; the cursor is the endpoint's creation time and ID.
func ParsePage(t tenant.Tenant, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, "webhook-endpoints/"+t.ID.String(), 2, true)
}

// List returns one page of the workspace's webhook endpoints, newest first, page.Limit rows, for
// api.Paginate; the cursor is the creation time and the ID.
func (s *Service) List(ctx context.Context, t tenant.Tenant, page api.Page) ([]db.WebhookEndpoint, error) {
	createdAt, afterID, err := pageCursor(page)
	if err != nil {
		return nil, err
	}
	if page.Reverse {
		rows, err := s.store.ListWebhookEndpointsByTenantReverse(ctx, db.ListWebhookEndpointsByTenantReverseParams{
			TenantID: t.ID, HasCursor: page.HasCursor(), BeforeCreatedAt: createdAt,
			BeforeID: afterID, Limit: page.Limit(),
		})
		if err != nil {
			return nil, fmt.Errorf("webhook: list: %w", err)
		}
		return rows, nil
	}
	rows, err := s.store.ListWebhookEndpointsByTenant(ctx, db.ListWebhookEndpointsByTenantParams{
		TenantID: t.ID, HasCursor: page.HasCursor(), AfterCreatedAt: createdAt,
		AfterID: afterID, Limit: page.Limit(),
	})
	if err != nil {
		return nil, fmt.Errorf("webhook: list: %w", err)
	}
	return rows, nil
}

// pageCursor reads a page's position from its token: the creation time and ID of the row it
// continues from, or the zero values when it starts at either end.
func pageCursor(page api.Page) (pgtype.Timestamptz, uuid.UUID, error) {
	if !page.HasCursor() {
		return pgtype.Timestamptz{}, uuid.Nil(), nil
	}
	createdAt, err := time.Parse(time.RFC3339Nano, page.Cursor[0])
	if err != nil {
		return pgtype.Timestamptz{}, uuid.Nil(), api.ErrInvalidPageToken
	}
	id, err := uuid.Parse(page.Cursor[1])
	if err != nil {
		return pgtype.Timestamptz{}, uuid.Nil(), api.ErrInvalidPageToken
	}
	return pgtype.Timestamptz{Time: createdAt, Valid: true}, id, nil
}

// cursor is an endpoint's sort key: its creation time and ID.
func cursor(row db.WebhookEndpoint) []string {
	return []string{row.CreatedAt.UTC().Format(time.RFC3339Nano), row.ID.String()}
}
