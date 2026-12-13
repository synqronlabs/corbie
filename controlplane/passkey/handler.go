// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package passkey

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/go-faster/jx"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the passkey operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs. A nil service means the deployment
// does not offer passkeys, and every operation answers 503.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// BeginPasskeyRegistration starts attaching a passkey to the signed-in user.
func (h *Handler) BeginPasskeyRegistration(ctx context.Context) (gen.BeginPasskeyRegistrationRes, error) {
	if h.svc == nil {
		return api.Fail[gen.BeginPasskeyRegistrationRes](ctx, h.errs, ErrNotConfigured), nil
	}
	p, ok := identity.FromContext(ctx)
	if !ok || p.Kind != identity.Human {
		return api.Fail[gen.BeginPasskeyRegistrationRes](ctx, h.errs, identity.ErrUnauthenticated), nil
	}
	started, err := h.svc.BeginRegistration(ctx, p.UserID)
	if err != nil {
		return api.Fail[gen.BeginPasskeyRegistrationRes](ctx, h.errs, err), nil
	}
	options, err := freeform(started.Options.Response)
	if err != nil {
		return api.Fail[gen.BeginPasskeyRegistrationRes](ctx, h.errs, err), nil
	}
	return &gen.PasskeyCeremonyHeaders{
		XTraceID: api.TraceID(ctx),
		Response: gen.PasskeyCeremony{CeremonyID: started.CeremonyID, PublicKey: gen.PasskeyCeremonyPublicKey(options)},
	}, nil
}

// FinishPasskeyRegistration verifies the browser's credential and attaches it.
func (h *Handler) FinishPasskeyRegistration(ctx context.Context, req *gen.PasskeyRegistrationFinishRequest) (gen.FinishPasskeyRegistrationRes, error) {
	if h.svc == nil {
		return api.Fail[gen.FinishPasskeyRegistrationRes](ctx, h.errs, ErrNotConfigured), nil
	}
	p, ok := identity.FromContext(ctx)
	if !ok || p.Kind != identity.Human {
		return api.Fail[gen.FinishPasskeyRegistrationRes](ctx, h.errs, identity.ErrUnauthenticated), nil
	}
	body, err := json.Marshal(req.Credential)
	if err != nil {
		return api.Fail[gen.FinishPasskeyRegistrationRes](ctx, h.errs, fmt.Errorf("%w: %w", ErrInvalidRegistration, err)), nil
	}
	method, err := h.svc.FinishRegistration(ctx, p.UserID, req.CeremonyID, body)
	if err != nil {
		return api.Fail[gen.FinishPasskeyRegistrationRes](ctx, h.errs, err), nil
	}
	return &gen.SignInMethodHeaders{XTraceID: api.TraceID(ctx), Response: methodResponse(method)}, nil
}

// BeginPasskeySignIn starts a discoverable passkey sign-in.
func (h *Handler) BeginPasskeySignIn(ctx context.Context, req *gen.PasskeySignInBeginRequest) (gen.BeginPasskeySignInRes, error) {
	if h.svc == nil {
		return api.Fail[gen.BeginPasskeySignInRes](ctx, h.errs, ErrNotConfigured), nil
	}
	started, err := h.svc.BeginSignIn(ctx, req.ReturnTo.String(), req.CodeChallenge)
	if err != nil {
		return api.Fail[gen.BeginPasskeySignInRes](ctx, h.errs, err), nil
	}
	options, err := freeform(started.Options.Response)
	if err != nil {
		return api.Fail[gen.BeginPasskeySignInRes](ctx, h.errs, err), nil
	}
	return &gen.PasskeyCeremonyHeaders{
		XTraceID: api.TraceID(ctx),
		Response: gen.PasskeyCeremony{CeremonyID: started.CeremonyID, PublicKey: gen.PasskeyCeremonyPublicKey(options)},
	}, nil
}

// FinishPasskeySignIn verifies the assertion and returns the dashboard URL with a one-time code.
func (h *Handler) FinishPasskeySignIn(ctx context.Context, req *gen.PasskeySignInFinishRequest) (gen.FinishPasskeySignInRes, error) {
	if h.svc == nil {
		return api.Fail[gen.FinishPasskeySignInRes](ctx, h.errs, ErrNotConfigured), nil
	}
	body, err := json.Marshal(req.Credential)
	if err != nil {
		return api.Fail[gen.FinishPasskeySignInRes](ctx, h.errs, fmt.Errorf("%w: %w", ErrAuthentication, err)), nil
	}
	redirect, err := h.svc.FinishSignIn(ctx, req.CeremonyID, body)
	if err != nil {
		return api.Fail[gen.FinishPasskeySignInRes](ctx, h.errs, err), nil
	}
	target, err := url.Parse(redirect)
	if err != nil {
		return api.Fail[gen.FinishPasskeySignInRes](ctx, h.errs, fmt.Errorf("passkey: redirect: %w", err)), nil
	}
	return &gen.PasskeySignInFinishHeaders{
		XTraceID: api.TraceID(ctx),
		Response: gen.PasskeySignInFinish{RedirectTo: *target},
	}, nil
}

// freeform turns WebAuthn options into the contract's free-form object, one raw JSON value per
// member. jx.Raw is a byte slice, which encoding/json would read as base64, so the members are
// decoded as json.RawMessage first.
func freeform(value any) (map[string]jx.Raw, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("passkey: encode options: %w", err)
	}
	members := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &members); err != nil {
		return nil, fmt.Errorf("passkey: decode options: %w", err)
	}
	out := make(map[string]jx.Raw, len(members))
	for key, member := range members {
		out[key] = jx.Raw(member)
	}
	return out, nil
}

func methodResponse(row db.UserIdentity) gen.SignInMethod {
	method := gen.SignInMethod{
		ID: row.ID, ProviderKind: gen.SignInMethodKind(row.ProviderKind),
		EmailVerified: row.EmailVerified, CreatedAt: row.CreatedAt.UTC(), LastUsedAt: row.LastSeenAt.UTC(),
	}
	if row.Email != nil {
		method.Email = gen.NewOptString(*row.Email)
	}
	return method
}
