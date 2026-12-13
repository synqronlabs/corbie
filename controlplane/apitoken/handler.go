// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package apitoken

import (
	"context"
	"errors"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// errNoPrincipal is an operation that reached its handler without the security handler.
var errNoPrincipal = errors.New("apitoken: the operation's principal was not resolved")

// Handler answers the API token operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// ListAPITokens returns one page of the workspace's tokens, newest first.
func (h *Handler) ListAPITokens(ctx context.Context, params gen.ListAPITokensParams) (gen.ListAPITokensRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListAPITokensRes](ctx, h.errs, err), nil
	}
	page, err := api.ParsePage(params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""), "api-tokens/"+t.ID.String(), 2, false)
	if err != nil {
		return api.Fail[gen.ListAPITokensRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, page)
	if err != nil {
		return api.Fail[gen.ListAPITokensRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, Cursor)
	if err != nil {
		return api.Fail[gen.ListAPITokensRes](ctx, h.errs, err), nil
	}
	out := make([]gen.APIToken, len(rows))
	for i, row := range rows {
		out[i] = toAPI(row)
	}
	res := &gen.ListAPITokensOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// CreateAPIToken issues a token, shown once.
func (h *Handler) CreateAPIToken(ctx context.Context, req *gen.CreateAPITokenRequest, params gen.CreateAPITokenParams) (gen.CreateAPITokenRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateAPITokenRes](ctx, h.errs, err), nil
	}
	creator, ok := identity.FromContext(ctx)
	if !ok {
		return api.Fail[gen.CreateAPITokenRes](ctx, h.errs, errNoPrincipal), nil
	}
	request := Request{Name: req.Name, Scopes: req.Scopes}
	if expires, ok := req.ExpiresAt.Get(); ok {
		request.ExpiresAt = &expires
	}
	token, row, err := h.svc.Create(ctx, t, creator, request)
	if err != nil {
		return api.Fail[gen.CreateAPITokenRes](ctx, h.errs, err), nil
	}
	return &gen.IssuedAPITokenHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/api-tokens/" + row.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: gen.IssuedAPIToken{Token: token, APIToken: toAPI(row)},
	}, nil
}

// RevokeAPIToken revokes a token.
func (h *Handler) RevokeAPIToken(ctx context.Context, params gen.RevokeAPITokenParams) (gen.RevokeAPITokenRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.RevokeAPITokenRes](ctx, h.errs, err), nil
	}
	actor, ok := identity.FromContext(ctx)
	if !ok {
		return api.Fail[gen.RevokeAPITokenRes](ctx, h.errs, errNoPrincipal), nil
	}
	if err := h.svc.Revoke(ctx, t, actor, params.TokenID); err != nil {
		return api.Fail[gen.RevokeAPITokenRes](ctx, h.errs, err), nil
	}
	return &gen.RevokeAPITokenNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// toAPI is a token as the API shows it, without its value.
func toAPI(row db.ApiToken) gen.APIToken {
	out := gen.APIToken{ID: row.ID, Name: row.Name, Scopes: row.Scopes, CreatedAt: row.CreatedAt.UTC()}
	if row.CreatedBy != nil {
		out.CreatedBy = gen.NewOptUUID(*row.CreatedBy)
	}
	if row.ExpiresAt.Valid {
		out.ExpiresAt = gen.NewOptDateTime(row.ExpiresAt.Time.UTC())
	}
	if row.LastUsedAt.Valid {
		out.LastUsedAt = gen.NewOptDateTime(row.LastUsedAt.Time.UTC())
	}
	return out
}
