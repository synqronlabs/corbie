// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package signin_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/identity"
	"corbie.sh/identity/signin"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

func TestIntegrationSignInFindsTheUserByIssuerAndSubject(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	accounts, err := signin.NewAccounts(tx, signin.SignUp{Open: true})
	require.NoError(t, err)
	claims := signin.Claims{Issuer: "https://issuer.example", Subject: "42", Kind: "oidc", Email: "ada@example.com", EmailVerified: true, Name: "Ada"}

	// Two first sign-ins at once make one user.
	var wg sync.WaitGroup
	ids := make([]uuid.UUID, 2)
	for i := range ids {
		wg.Go(func() {
			user, _, err := accounts.SignIn(ctx, claims)
			assert.NoError(t, err)
			ids[i] = user
		})
	}
	wg.Wait()
	assert.Equal(t, ids[0], ids[1])
	user, err := q.GetUser(ctx, ids[0])
	require.NoError(t, err)
	assert.Equal(t, "ada@example.com", *user.Email)

	changed := claims
	changed.Email, changed.EmailVerified = "ada@new.example", false
	again, identityID, err := accounts.SignIn(ctx, changed)
	require.NoError(t, err)
	assert.Equal(t, ids[0], again, "the email is not the identity")
	found, err := q.GetUserIdentityBySubject(ctx, db.GetUserIdentityBySubjectParams{Issuer: claims.Issuer, Subject: claims.Subject})
	require.NoError(t, err)
	assert.Equal(t, identityID, found.UserIdentity.ID)
	assert.False(t, found.UserIdentity.EmailVerified, "the identity records what the provider says now")

	unverified := signin.Claims{Issuer: "https://issuer.example", Subject: "43", Kind: "oidc", Email: "eve@example.com"}
	other, _, err := accounts.SignIn(ctx, unverified)
	require.NoError(t, err)
	otherUser, err := q.GetUser(ctx, other)
	require.NoError(t, err)
	assert.Nil(t, otherUser.Email, "an unverified email is never the notification address")

	_, err = pool.Exec(ctx, `UPDATE users SET status = 'disabled' WHERE id = $1`, ids[0])
	require.NoError(t, err)
	_, _, err = accounts.SignIn(ctx, claims)
	require.ErrorIs(t, err, identity.ErrUnauthenticated)
}

// signUpFixture is an empty installation whose accounts follow signUp.
func signUpFixture(t *testing.T, signUp signin.SignUp) (context.Context, *db.Queries, *signin.Accounts, func() int) {
	t.Helper()
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	accounts, err := signin.NewAccounts(tx, signUp)
	require.NoError(t, err)
	users := func() int {
		var n int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n))
		return n
	}
	return ctx, db.New(pool), accounts, users
}

func person(subject, email string, verified bool) signin.Claims {
	return signin.Claims{Issuer: "https://issuer.example", Subject: subject, Kind: "oidc", Email: email, EmailVerified: verified}
}

func invite(ctx context.Context, t *testing.T, q *db.Queries, email string, expires time.Time) {
	t.Helper()
	tenant, err := q.CreateTenant(ctx, "acme-"+uuid.NewV7().String()[24:])
	require.NoError(t, err)
	_, err = q.CreateInvite(ctx, db.CreateInviteParams{TenantID: tenant.ID, Role: "operator", Email: email, ExpiresAt: expires})
	require.NoError(t, err)
}

func TestIntegrationSignUpInviteOnly(t *testing.T) {
	ctx, q, accounts, users := signUpFixture(t, signin.SignUp{})

	// Two first sign-ins of different people at once: exactly one becomes the first user.
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			_, _, errs[i] = accounts.SignIn(ctx, person(string(rune('a'+i)), "", false))
		})
	}
	wg.Wait()
	first, refused := "", 0
	for i, err := range errs {
		if err != nil {
			require.ErrorIs(t, err, identity.ErrSignUpClosed)
			refused++
			continue
		}
		first = string(rune('a' + i))
	}
	assert.Equal(t, 1, refused, "one first user, and the other refused")
	assert.Equal(t, 1, users())

	_, _, err := accounts.SignIn(ctx, person("stranger", "eve@example.com", true))
	require.ErrorIs(t, err, identity.ErrSignUpClosed, "no invite")

	invite(ctx, t, q, "Bob@Example.com", time.Now().Add(time.Hour))
	_, _, err = accounts.SignIn(ctx, person("bob-unverified", "bob@example.com", false))
	require.ErrorIs(t, err, identity.ErrSignUpClosed, "an invite needs a verified address")
	_, _, err = accounts.SignIn(ctx, person("bob", "bob@example.com", true))
	require.NoError(t, err, "a pending invite admits its verified address, in any case")

	invite(ctx, t, q, "carol@example.com", time.Now().Add(-time.Minute))
	_, _, err = accounts.SignIn(ctx, person("carol", "carol@example.com", true))
	require.ErrorIs(t, err, identity.ErrSignUpClosed, "an expired invite admits no one")

	_, _, err = accounts.SignIn(ctx, person(first, "", false))
	require.NoError(t, err, "the first user still signs in")
	assert.Equal(t, 2, users())
}

func TestIntegrationSignUpByDomain(t *testing.T) {
	ctx, q, accounts, users := signUpFixture(t, signin.SignUp{Domains: []string{"example.com"}})
	_, _, err := accounts.SignIn(ctx, person("first", "root@elsewhere.test", false))
	require.NoError(t, err, "the first user of an empty installation")

	_, _, err = accounts.SignIn(ctx, person("ada", "Ada@EXAMPLE.com", true))
	require.NoError(t, err, "a verified address at an admitted domain")
	_, _, err = accounts.SignIn(ctx, person("eve", "eve@example.com", false))
	require.ErrorIs(t, err, identity.ErrSignUpClosed, "an unverified address")
	_, _, err = accounts.SignIn(ctx, person("mallory", "mallory@mail.example.com", true))
	require.ErrorIs(t, err, identity.ErrSignUpClosed, "a subdomain is another domain")
	_, _, err = accounts.SignIn(ctx, person("trudy", "trudy@example.com.evil.test", true))
	require.ErrorIs(t, err, identity.ErrSignUpClosed)

	invite(ctx, t, q, "dan@partner.test", time.Now().Add(time.Hour))
	_, _, err = accounts.SignIn(ctx, person("dan", "dan@partner.test", true))
	require.NoError(t, err, "an invite admits an address outside the domains")
	assert.Equal(t, 3, users())
}

func TestIntegrationSignUpOpen(t *testing.T) {
	ctx, _, accounts, users := signUpFixture(t, signin.SignUp{Open: true})
	for _, subject := range []string{"one", "two"} {
		_, _, err := accounts.SignIn(ctx, person(subject, "", false))
		require.NoError(t, err)
	}
	assert.Equal(t, 2, users())
}
