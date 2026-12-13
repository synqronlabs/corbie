// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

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
	// ErrSignInMethodLinked is a provider identity already attached to an account. The answer does
	// not say whose account, so the caller cannot probe for one.
	ErrSignInMethodLinked = errors.New("identity: sign-in method is attached to another account")
	// ErrSignUpClosed is a first sign-in the sign-up mode does not admit: no user was created.
	ErrSignUpClosed = errors.New("identity: sign-up is closed to this person")
)
