// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package autoreply

import (
	"context"
	"fmt"

	"uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// ParsePage reads an auto-reply template list's page. The list has no filters, so the token is
// bound to the workspace alone; it is navigable, so a reverse token reads the previous page.
func ParsePage(t tenant.Tenant, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, t.ID.String()+"?", 2, true)
}

// List returns one page of the workspace's templates ordered by case-insensitive reference and then
// ID, page.Limit rows, for api.Paginate; the cursor is the reference and the ID.
func (s *Service) List(ctx context.Context, t tenant.Tenant, page api.Page) ([]Template, error) {
	rows, err := s.listRows(ctx, t.ID, page)
	if err != nil {
		return nil, err
	}
	return s.describeAll(ctx, t.ID, rows)
}

// listRows reads one page in the direction the page names.
func (s *Service) listRows(ctx context.Context, tenantID uuid.UUID, page api.Page) ([]db.AutoReplyTemplate, error) {
	var afterID uuid.UUID
	if page.HasCursor() {
		parsed, err := uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		afterID = parsed
	}
	ref := cursorRef(page)
	if page.Reverse {
		rows, err := s.store.ListAutoReplyTemplatesByTenantReverse(ctx, db.ListAutoReplyTemplatesByTenantReverseParams{
			TenantID: tenantID, HasCursor: page.HasCursor(), BeforeTemplateRef: ref, BeforeID: afterID, Limit: page.Limit(),
		})
		if err != nil {
			return nil, fmt.Errorf("autoreply: list: %w", err)
		}
		return rows, nil
	}
	rows, err := s.store.ListAutoReplyTemplatesByTenant(ctx, db.ListAutoReplyTemplatesByTenantParams{
		TenantID: tenantID, HasCursor: page.HasCursor(), AfterTemplateRef: ref, AfterID: afterID, Limit: page.Limit(),
	})
	if err != nil {
		return nil, fmt.Errorf("autoreply: list: %w", err)
	}
	return rows, nil
}

// cursorRef is the reference part of a page's cursor, empty when the page starts at an end.
func cursorRef(page api.Page) string {
	if !page.HasCursor() {
		return ""
	}
	return page.Cursor[0]
}

// describeAll pairs every row with its summary and sender readiness, reading the workspace's
// sending domains once.
func (s *Service) describeAll(ctx context.Context, tenantID uuid.UUID, rows []db.AutoReplyTemplate) ([]Template, error) {
	readinessRows, err := s.store.ListDomainSendingReadinessByTenant(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("autoreply: list sending domains: %w", err)
	}
	domains := make(map[string]db.ListDomainSendingReadinessByTenantRow, len(readinessRows))
	for _, domain := range readinessRows {
		domains[normalizeSendingDomain(domain.DomainName)] = domain
	}
	out := make([]Template, len(rows))
	for i, row := range rows {
		out[i], err = buildTemplate(row, readinessFromDomains(row.FromAddress, domains))
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
