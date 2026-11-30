package identity

import "errors"

// The identity errors an operation's authorization answers with.
var (
	// ErrUnauthenticated is a missing, unknown, expired, revoked, or disabled credential. Which one
	// is logged, never answered.
	ErrUnauthenticated = errors.New("identity: unauthenticated")
	// ErrForbidden is a principal without the operation's scopes, or a credential of the wrong kind.
	ErrForbidden = errors.New("identity: forbidden")
	// ErrNoWorkspace is a workspace the principal does not belong to. It is answered as the
	// workspace not existing, so a caller cannot learn which slugs exist.
	ErrNoWorkspace = errors.New("identity: not a member")
)
