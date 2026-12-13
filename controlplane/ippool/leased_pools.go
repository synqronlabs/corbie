// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ippool

import (
	"context"
	"fmt"
	"uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// leasedPoolPagePrefix binds the workspace's leased-pool page tokens to that list.
const leasedPoolPagePrefix = "dedicated-ippools/"

// ParseLeasedPoolPage reads a workspace's leased-pool list page.
func ParseLeasedPoolPage(t tenant.Tenant, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, leasedPoolPagePrefix+t.ID.String(), 2, false)
}

// ListLeasedPools returns one page of the active dedicated IP pools leased to the workspace, in
// case-insensitive name order: page.Limit rows, for api.Paginate.
func (s *Service) ListLeasedPools(ctx context.Context, t tenant.Tenant, page api.Page) ([]db.ListDedicatedIPPoolsByTenantRow, error) {
	var afterName string
	var afterID uuid.UUID
	if page.HasCursor() {
		afterName = page.Cursor[0]
		var err error
		afterID, err = uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
	}
	rows, err := s.store.ListDedicatedIPPoolsByTenant(ctx, db.ListDedicatedIPPoolsByTenantParams{
		TenantID: t.ID, HasCursor: page.HasCursor(), AfterName: afterName, AfterID: afterID, Limit: page.Limit(),
	})
	if err != nil {
		return nil, fmt.Errorf("ippool: list leased pools: %w", err)
	}
	return rows, nil
}

// ListTenantDedicatedIPPools returns one page of the active dedicated IP pools leased to the
// workspace.
func (h *Handler) ListTenantDedicatedIPPools(ctx context.Context, params gen.ListTenantDedicatedIPPoolsParams) (gen.ListTenantDedicatedIPPoolsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListTenantDedicatedIPPoolsRes](ctx, h.errs, err), nil
	}
	page, err := ParseLeasedPoolPage(t, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListTenantDedicatedIPPoolsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListLeasedPools(ctx, t, page)
	if err != nil {
		return api.Fail[gen.ListTenantDedicatedIPPoolsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(row db.ListDedicatedIPPoolsByTenantRow) []string {
		return []string{row.Name, row.ID.String()}
	})
	if err != nil {
		return api.Fail[gen.ListTenantDedicatedIPPoolsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.TenantDedicatedIPPool, len(rows))
	for i, row := range rows {
		out[i] = gen.TenantDedicatedIPPool{
			ID: row.ID, Name: row.Name,
			StreamType: gen.TenantDedicatedIPPoolStreamType(row.StreamType), Ref: row.Ref,
		}
	}
	res := &gen.ListTenantDedicatedIPPoolsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}
