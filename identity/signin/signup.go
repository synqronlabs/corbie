// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package signin

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// SignUp says who a first sign-in may make a user (control_plane.identity.sign_up). An existing
// user always signs in, and so does the first user of an installation that has none. Otherwise a
// person needs Open, a pending invite to a verified address they hold, or a verified address at one
// of Domains.
type SignUp struct {
	// Open admits anyone the providers authenticate.
	Open bool
	// Domains are lower-case email domains, matched exactly.
	Domains []string
}

// admit returns identity.ErrSignUpClosed unless the claims may become a new user. It runs in the
// transaction that creates the user, and holds the sign-up lock until it ends, so the check for an
// empty installation and the user it admits cannot interleave with another first sign-in.
func (s SignUp) admit(ctx context.Context, q db.Querier, claims Claims) error {
	if s.Open {
		return nil
	}
	if err := q.LockSignUp(ctx); err != nil {
		return fmt.Errorf("signin: lock sign-up: %w", err)
	}
	exists, err := q.AnyUserExists(ctx)
	if err != nil {
		return fmt.Errorf("signin: count users: %w", err)
	}
	if !exists {
		return nil
	}
	if !claims.EmailVerified || claims.Email == "" {
		return identity.ErrSignUpClosed
	}
	if slices.Contains(s.Domains, emailDomain(claims.Email)) {
		return nil
	}
	invited, err := q.PendingInviteExists(ctx, claims.Email)
	if err != nil {
		return fmt.Errorf("signin: find an invite: %w", err)
	}
	if !invited {
		return identity.ErrSignUpClosed
	}
	return nil
}

// emailDomain is the lower-case part after the last @, or "" for no address.
func emailDomain(email string) string {
	at := strings.LastIndexByte(email, '@')
	if at < 0 {
		return ""
	}
	return strings.ToLower(email[at+1:])
}
