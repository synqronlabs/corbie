package identity

import (
	"context"

	"github.com/google/uuid"
)

// Kind is what a principal is.
type Kind int

const (
	// Human is a person signed in with a session.
	Human Kind = iota + 1
	// Machine is a workspace API token.
	Machine
)

// Principal is who a request is, resolved from its bearer token. It carries no secret.
type Principal struct {
	Kind Kind
	// UserID is the signed-in person; for a machine, nil.
	UserID uuid.UUID
	// SessionID is the session a human's request was made with.
	SessionID uuid.UUID
	// IdentityID is the provider identity a human's session was signed in with.
	IdentityID uuid.UUID
	// TokenID is the API token a machine's request was made with.
	TokenID uuid.UUID
	// PlatformAdmin is set for a person an operator made a platform administrator.
	PlatformAdmin bool
	// TenantID is the workspace the operation is in, for a tenant-bound operation.
	TenantID uuid.UUID
	// Role is a human's role in TenantID.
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

// Actor names the principal in audit and hold history: user:<id> or api_token:<id>.
func (p Principal) Actor() string {
	if p.Kind == Machine {
		return "api_token:" + p.TokenID.String()
	}
	return "user:" + p.UserID.String()
}
