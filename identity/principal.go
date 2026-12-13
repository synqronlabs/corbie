// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package identity

import (
	"context"

	"uuid"
)

// Kind is what a principal is.
type Kind int

const (
	// Human is a person signed in with a session.
	Human Kind = iota + 1
	// Machine is an API token.
	Machine
	// App is a connected app's installation in one workspace.
	App
)

// Principal is who a request is, resolved from its bearer token. It carries no secret.
type Principal struct {
	Kind Kind
	// UserID is the signed-in person; for a machine, nil, and for an app, the
	// member whose authority the installation borrows.
	UserID uuid.UUID
	// SessionID is the session a human's request was made with.
	SessionID uuid.UUID
	// IdentityID is the provider identity a human's session was signed in with.
	IdentityID uuid.UUID
	// IdentityKind is that identity's kind: oidc, github, or webauthn. A passkey session carries
	// no email, so a workspace that requires SSO must not accept it.
	IdentityKind string
	// TokenID is the API token a machine's request was made with.
	TokenID uuid.UUID
	// InstallationID is the connected-app installation an app's request was made
	// with.
	InstallationID uuid.UUID
	// PlatformAdmin is set for a person an operator made a platform administrator.
	PlatformAdmin bool
	// TenantID is the workspace the operation is in, for a tenant-bound operation.
	TenantID uuid.UUID
	// Role is a human's role in TenantID; for an app, the approver's current role.
	Role Role
	// Scopes are what the principal may do in TenantID.
	Scopes []string
}

type principalKey struct{}

// WithPrincipal returns ctx carrying p.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// FromContext returns the principal the security handler resolved.
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// Actor names the principal in audit and hold history: user:<id>, api_token:<id>, or
// app_installation:<id>.
func (p Principal) Actor() string {
	switch p.Kind {
	case Machine:
		return "api_token:" + p.TokenID.String()
	case App:
		return "app_installation:" + p.InstallationID.String()
	default:
		return "user:" + p.UserID.String()
	}
}
