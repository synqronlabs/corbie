// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package signin answers the public sign-in operations over identity/signin's flow.
package signin

import (
	"context"
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/identity"
	"corbie.sh/identity/signin"
)

// Errors is sign-in's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: signin.ErrUnknownProvider, Status: http.StatusNotFound, Code: "provider_not_found", Detail: "the sign-in provider is not offered"},
	{Err: signin.ErrReturnURL, Status: http.StatusBadRequest, Code: "invalid_return_to", Detail: "return_to is not a dashboard URL of this installation"},
	{Err: signin.ErrState, Status: http.StatusBadRequest, Code: "invalid_sign_in_state", Detail: "the sign-in is unknown or has expired; start again"},
	{Err: signin.ErrProviderUnavailable, Status: http.StatusServiceUnavailable, Code: "provider_unavailable", Detail: "the sign-in provider cannot be reached; try again"},
	{Err: signin.ErrCode, Status: http.StatusBadRequest, Code: "invalid_sign_in_code", Detail: "the sign-in code is unknown, expired, used, or does not match its verifier"},
	{Err: identity.ErrSignInMethodLinked, Status: http.StatusConflict, Code: "sign_in_method_linked", Detail: "this sign-in method is already attached to another account"},
}

// Handler answers the sign-in operations. The composed server embeds it.
type Handler struct {
	flow *signin.Flow
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(flow *signin.Flow, errs *api.Errors) (*Handler, error) {
	if flow == nil || errs == nil {
		return nil, errors.New("signin: the flow and the error mapping are required")
	}
	return &Handler{flow: flow, errs: errs}, nil
}

// ListSignInProviders returns the providers offered, in configuration order.
func (h *Handler) ListSignInProviders(ctx context.Context) (gen.ListSignInProvidersRes, error) {
	providers := h.flow.Providers()
	out := make([]gen.SignInProvider, len(providers))
	for i, p := range providers {
		out[i] = gen.SignInProvider{ID: gen.ProviderID(p.ID()), Kind: gen.SignInProviderKind(p.Kind()), DisplayName: p.DisplayName()}
	}
	return &gen.ListSignInProvidersOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// StartSignIn redirects the browser to the provider.
func (h *Handler) StartSignIn(ctx context.Context, params gen.StartSignInParams) (gen.StartSignInRes, error) {
	location, err := h.flow.Start(ctx, string(params.ProviderID), params.ReturnTo.String(), params.CodeChallenge)
	if err != nil {
		return api.Fail[gen.StartSignInRes](ctx, h.errs, err), nil
	}
	return &gen.StartSignInFound{Location: gen.NewOptString(location), XTraceID: api.TraceID(ctx)}, nil
}

// CompleteSignIn takes the provider's answer and redirects the browser to the dashboard.
func (h *Handler) CompleteSignIn(ctx context.Context, params gen.CompleteSignInParams) (gen.CompleteSignInRes, error) {
	location, err := h.flow.Callback(ctx, string(params.ProviderID), params.State, params.Code.Or(""), params.Error.Or(""))
	if err != nil {
		return api.Fail[gen.CompleteSignInRes](ctx, h.errs, err), nil
	}
	return &gen.CompleteSignInFound{Location: gen.NewOptString(location), XTraceID: api.TraceID(ctx)}, nil
}

// ExchangeSignInCode redeems a one-time code for a session.
func (h *Handler) ExchangeSignInCode(ctx context.Context, req *gen.SignInExchangeRequest) (gen.ExchangeSignInCodeRes, error) {
	token, expires, err := h.flow.Exchange(ctx, req.Code, req.CodeVerifier)
	if err != nil {
		return api.Fail[gen.ExchangeSignInCodeRes](ctx, h.errs, err), nil
	}
	return &gen.SessionHeaders{XTraceID: api.TraceID(ctx), Response: gen.Session{SessionToken: token, ExpiresAt: expires.UTC()}}, nil
}
