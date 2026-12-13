// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package me_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/me"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

type methodFixture struct {
	svc  *me.Service
	q    *db.Queries
	pool *pgxpool.Pool
}

func newMethodFixture(t *testing.T) methodFixture {
	t.Helper()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	svc, err := me.NewService(me.Options{Store: q, Tx: testTx(t, pool)})
	require.NoError(t, err)
	return methodFixture{svc: svc, q: q, pool: pool}
}

func TestIntegrationSignInMethodsAreListedAndRemoved(t *testing.T) {
	f := newMethodFixture(t)
	ctx := context.Background()
	user, err := f.q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada"})
	require.NoError(t, err)
	first := addIdentity(t, f.q, user.ID, "ada@example.test", true)
	second := addIdentity(t, f.q, user.ID, "ada@other.test", false)
	p := identity.Principal{Kind: identity.Human, UserID: user.ID, SessionID: uuid.New(), IdentityID: first}

	methods, err := f.svc.ListSignInMethods(ctx, p)
	require.NoError(t, err)
	require.Len(t, methods, 2, "every method is listed")
	assert.Equal(t, first, methods[0].ID)
	assert.Equal(t, "oidc", methods[0].ProviderKind)
	assert.Equal(t, "ada@example.test", *methods[0].Email)
	assert.True(t, methods[0].EmailVerified)
	assert.False(t, methods[1].EmailVerified)

	_, err = f.q.CreateAuthSession(ctx, db.CreateAuthSessionParams{
		TokenHash: []byte("session-signed-in-with-first"), UserID: user.ID, IdentityID: first,
		ExpiresAt: time.Now().Add(time.Hour),
	})
	require.NoError(t, err)
	require.NoError(t, f.svc.RemoveSignInMethod(ctx, p, first))
	_, err = f.q.GetAuthSessionByTokenHash(ctx, []byte("session-signed-in-with-first"))
	require.ErrorIs(t, err, pgx.ErrNoRows, "removing a method ends the sessions it created")

	require.ErrorIs(t, f.svc.RemoveSignInMethod(ctx, p, second), me.ErrLastIdentityProvider)
	assert.ErrorIs(t, f.svc.RemoveSignInMethod(ctx, p, uuid.New()), me.ErrSignInMethodNotFound)
}

func TestIntegrationAPasskeyDoesNotCountAsTheLastProvider(t *testing.T) {
	f := newMethodFixture(t)
	ctx := context.Background()
	user, err := f.q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada"})
	require.NoError(t, err)
	provider := addIdentity(t, f.q, user.ID, "ada@example.test", true)
	passkey := addPasskeyIdentity(t, f.q, user.ID)
	p := identity.Principal{Kind: identity.Human, UserID: user.ID, SessionID: uuid.New(), IdentityID: provider}

	err = f.svc.RemoveSignInMethod(ctx, p, provider)
	require.ErrorIs(t, err, me.ErrLastIdentityProvider, "a passkey does not replace the last provider")
	assert.True(t, exists(t, f.pool, `SELECT 1 FROM user_identities WHERE id = $1`, provider))
	assert.True(t, exists(t, f.pool, `SELECT 1 FROM user_identities WHERE id = $1`, passkey))

	require.NoError(t, f.svc.RemoveSignInMethod(ctx, p, passkey),
		"a passkey can be removed while a provider remains")
	assert.True(t, exists(t, f.pool, `SELECT 1 FROM user_identities WHERE id = $1`, provider))
	assert.False(t, exists(t, f.pool, `SELECT 1 FROM user_identities WHERE id = $1`, passkey))
}

func TestIntegrationAPasskeyOnlyAccountMustLinkAProviderFirst(t *testing.T) {
	f := newMethodFixture(t)
	ctx := context.Background()
	user, err := f.q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada"})
	require.NoError(t, err)
	first := addPasskeyIdentity(t, f.q, user.ID)
	second := addPasskeyIdentity(t, f.q, user.ID)
	p := identity.Principal{Kind: identity.Human, UserID: user.ID, SessionID: uuid.New(), IdentityID: first}

	err = f.svc.RemoveSignInMethod(ctx, p, first)
	require.ErrorIs(t, err, me.ErrLastIdentityProvider,
		"a passkey-only account must link a provider before removing a passkey")
	assert.True(t, exists(t, f.pool, `SELECT 1 FROM user_identities WHERE id = $1`, first))
	assert.True(t, exists(t, f.pool, `SELECT 1 FROM user_identities WHERE id = $1`, second))

	provider := addIdentity(t, f.q, user.ID, "ada@example.test", true)
	require.NoError(t, f.svc.RemoveSignInMethod(ctx, p, first))
	require.NoError(t, f.svc.RemoveSignInMethod(ctx, p, second))
	assert.True(t, exists(t, f.pool, `SELECT 1 FROM user_identities WHERE id = $1`, provider))
}

func TestIntegrationAnotherAccountsMethodCannotBeRemoved(t *testing.T) {
	f := newMethodFixture(t)
	ctx := context.Background()
	owner, err := f.q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Owner"})
	require.NoError(t, err)
	other, err := f.q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Other"})
	require.NoError(t, err)
	method := addIdentity(t, f.q, owner.ID, "owner@example.test", true)
	addIdentity(t, f.q, other.ID, "other@example.test", true)
	p := identity.Principal{Kind: identity.Human, UserID: other.ID, SessionID: uuid.New(), IdentityID: method}

	err = f.svc.RemoveSignInMethod(ctx, p, method)
	require.ErrorIs(t, err, me.ErrSignInMethodNotFound)
	assert.True(t, exists(t, f.pool, `SELECT 1 FROM user_identities WHERE id = $1`, method))
}

func TestIntegrationConcurrentRemovalsKeepAMethod(t *testing.T) {
	f := newMethodFixture(t)
	ctx := context.Background()
	user, err := f.q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada"})
	require.NoError(t, err)
	first := addIdentity(t, f.q, user.ID, "ada@example.test", true)
	second := addIdentity(t, f.q, user.ID, "ada@other.test", true)
	p := identity.Principal{Kind: identity.Human, UserID: user.ID, SessionID: uuid.New(), IdentityID: first}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, id := range []uuid.UUID{first, second} {
		wg.Add(1)
		go func(id uuid.UUID) {
			defer wg.Done()
			errs <- f.svc.RemoveSignInMethod(ctx, p, id)
		}(id)
	}
	wg.Wait()
	close(errs)

	var succeeded, refused int
	for err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, me.ErrLastIdentityProvider):
			refused++
		default:
			t.Fatalf("unexpected removal error: %v", err)
		}
	}
	assert.Equal(t, 1, succeeded)
	assert.Equal(t, 1, refused, "the other removal sees one method left and refuses")
	methods, err := f.svc.ListSignInMethods(ctx, p)
	require.NoError(t, err)
	assert.Len(t, methods, 1)
}

func addPasskeyIdentity(t *testing.T, q *db.Queries, userID uuid.UUID) uuid.UUID {
	t.Helper()
	row, err := q.CreateUserIdentity(context.Background(), db.CreateUserIdentityParams{
		UserID: userID, Issuer: "https://passkey.example", Subject: uuid.New().String(),
		ProviderKind: "webauthn", EmailVerified: false,
	})
	require.NoError(t, err)
	return row.ID
}

func exists(t *testing.T, pool *pgxpool.Pool, query string, args ...any) bool {
	t.Helper()
	var one int
	err := pool.QueryRow(context.Background(), query, args...).Scan(&one)
	return err == nil
}
