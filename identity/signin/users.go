// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package signin

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// Tx runs a function in a transaction. api.TxRunner implements it.
type Tx interface {
	RunInTx(ctx context.Context, fn func(db.Querier) error) error
}

// Accounts finds or creates users by (issuer, subject). Signing in creates a user and nothing else,
// and only when SignUp admits the person.
type Accounts struct {
	tx     Tx
	signUp SignUp
}

// NewAccounts returns Accounts that admit new users as signUp says.
func NewAccounts(tx Tx, signUp SignUp) (*Accounts, error) {
	if tx == nil {
		return nil, errors.New("signin: transactions are required")
	}
	return &Accounts{tx: tx, signUp: signUp}, nil
}

// SignIn returns the user and identity the claims name, creating both on a first sign-in and
// recording the email the provider reports now. A disabled user is identity.ErrUnauthenticated.
func (a *Accounts) SignIn(ctx context.Context, claims Claims) (uuid.UUID, uuid.UUID, error) {
	if claims.Issuer == "" || claims.Subject == "" {
		return uuid.Nil(), uuid.Nil(), errors.New("signin: claims carry no issuer or subject")
	}
	var userID, identityID uuid.UUID
	run := func() error {
		return a.tx.RunInTx(ctx, func(q db.Querier) error {
			var err error
			userID, identityID, err = a.signIn(ctx, q, claims)
			return err
		})
	}
	err := run()
	if isUniqueViolation(err) {
		// Another first sign-in of the same identity committed between the read and the insert;
		// the retry finds it.
		err = run()
	}
	return userID, identityID, err
}

// Link attaches the identity the claims name to a signed-in user. The method must not already be
// attached anywhere, and the user must still be active. A conflict is identity.ErrSignInMethodLinked,
// which says neither whose account holds the method nor that this one does.
func (a *Accounts) Link(ctx context.Context, userID uuid.UUID, claims Claims) (uuid.UUID, error) {
	if claims.Issuer == "" || claims.Subject == "" {
		return uuid.Nil(), errors.New("signin: claims carry no issuer or subject")
	}
	var identityID uuid.UUID
	err := a.tx.RunInTx(ctx, func(q db.Querier) error {
		user, err := q.GetUser(ctx, userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return identity.ErrUnauthenticated
		}
		if err != nil {
			return fmt.Errorf("signin: read user: %w", err)
		}
		if user.Status != "active" {
			return identity.ErrUnauthenticated
		}
		created, err := q.CreateUserIdentity(ctx, db.CreateUserIdentityParams{
			UserID: userID, Issuer: claims.Issuer, Subject: claims.Subject, ProviderKind: claims.Kind,
			Email: optional(claims.Email), EmailVerified: claims.EmailVerified,
		})
		if isUniqueViolation(err) {
			return identity.ErrSignInMethodLinked
		}
		if err != nil {
			return fmt.Errorf("signin: link identity: %w", err)
		}
		identityID = created.ID
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			ActorID: userID.String(), ActorKind: identity.AuditHuman,
			Action: "identity.link", ResourceType: "user_identity", ResourceID: created.ID.String(), Status: "success",
			Details: map[string]any{"provider_kind": claims.Kind},
		})
	})
	return identityID, err
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func (a *Accounts) signIn(ctx context.Context, q db.Querier, claims Claims) (uuid.UUID, uuid.UUID, error) {
	email := optional(claims.Email)
	found, err := q.GetUserIdentityBySubject(ctx, db.GetUserIdentityBySubjectParams{Issuer: claims.Issuer, Subject: claims.Subject})
	switch {
	case err == nil:
		if found.UserStatus != "active" {
			return uuid.Nil(), uuid.Nil(), identity.ErrUnauthenticated
		}
		if _, err := q.TouchUserIdentity(ctx, db.TouchUserIdentityParams{ID: found.UserIdentity.ID, Email: email, EmailVerified: claims.EmailVerified}); err != nil {
			return uuid.Nil(), uuid.Nil(), fmt.Errorf("signin: record sign-in: %w", err)
		}
		return found.UserIdentity.UserID, found.UserIdentity.ID, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return uuid.Nil(), uuid.Nil(), fmt.Errorf("signin: read identity: %w", err)
	}
	if err := a.signUp.admit(ctx, q, claims); err != nil {
		return uuid.Nil(), uuid.Nil(), err
	}
	// The notification address is set only from a verified email.
	var notify *string
	if claims.EmailVerified {
		notify = email
	}
	user, err := q.CreateUser(ctx, db.CreateUserParams{DisplayName: claims.Name, Email: notify})
	if err != nil {
		return uuid.Nil(), uuid.Nil(), fmt.Errorf("signin: create user: %w", err)
	}
	created, err := q.CreateUserIdentity(ctx, db.CreateUserIdentityParams{
		UserID: user.ID, Issuer: claims.Issuer, Subject: claims.Subject, ProviderKind: claims.Kind,
		Email: email, EmailVerified: claims.EmailVerified,
	})
	if err != nil {
		return uuid.Nil(), uuid.Nil(), fmt.Errorf("signin: create identity: %w", err)
	}
	return user.ID, created.ID, nil
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
