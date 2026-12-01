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

// Accounts finds or creates users by (issuer, subject). Signing in creates a user and nothing else.
type Accounts struct {
	tx Tx
}

// NewAccounts returns Accounts.
func NewAccounts(tx Tx) (*Accounts, error) {
	if tx == nil {
		return nil, errors.New("signin: transactions are required")
	}
	return &Accounts{tx: tx}, nil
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
			userID, identityID, err = signIn(ctx, q, claims)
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

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func signIn(ctx context.Context, q db.Querier, claims Claims) (uuid.UUID, uuid.UUID, error) {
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
