// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package identity_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

func TestIntegrationSessionCreationWritesItsAuditRow(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	user, err := q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada"})
	require.NoError(t, err)
	identityRow, err := q.CreateUserIdentity(ctx, db.CreateUserIdentityParams{
		UserID: user.ID, Issuer: "https://issuer.example", Subject: "42", ProviderKind: "oidc",
	})
	require.NoError(t, err)
	sessions, err := identity.NewSessions(q, tx, time.Hour, time.Minute, nil)
	require.NoError(t, err)

	token, expires, err := sessions.Create(ctx, user.ID, identityRow.ID)
	require.NoError(t, err)
	require.NotEmpty(t, token)
	assert.True(t, expires.After(time.Now()))

	var actor, action, resource string
	require.NoError(t, pool.QueryRow(ctx, `SELECT actor_id, action, resource_id FROM audit_log WHERE action = 'session.sign_in'`).Scan(&actor, &action, &resource))
	assert.Equal(t, user.ID.String(), actor)
	stored, err := q.GetAuthSessionByTokenHash(ctx, identity.HashToken(token))
	require.NoError(t, err)
	assert.Equal(t, stored.AuthSession.ID.String(), resource)
}

func TestIntegrationAPasskeySessionCarriesItsIdentityKind(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	user, err := q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada"})
	require.NoError(t, err)
	identityRow, err := q.CreateUserIdentity(ctx, db.CreateUserIdentityParams{
		UserID: user.ID, Issuer: "example.org", Subject: "credential-id", ProviderKind: "webauthn",
	})
	require.NoError(t, err)
	sessions, err := identity.NewSessions(q, tx, time.Hour, time.Minute, nil)
	require.NoError(t, err)
	token, _, err := sessions.Create(ctx, user.ID, identityRow.ID)
	require.NoError(t, err)

	session, err := sessions.Authenticate(ctx, token)
	require.NoError(t, err)
	assert.Equal(t, "webauthn", session.IdentityKind, "a workspace that requires SSO can tell a passkey session apart")
}
