// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package signin_test

import (
	"context"
	"sync"
	"testing"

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
	accounts, err := signin.NewAccounts(tx)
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
