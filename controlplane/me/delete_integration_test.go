// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package me_test

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/me"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

func TestIntegrationDeletingAnEmptyAccountReleasesItsMethods(t *testing.T) {
	f := newMethodFixture(t)
	ctx := context.Background()
	user, err := f.q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada"})
	require.NoError(t, err)
	methodRow, err := f.q.CreateUserIdentity(ctx, db.CreateUserIdentityParams{
		UserID: user.ID, Issuer: "https://issuer.example", Subject: "released-method",
		ProviderKind: "oidc", Email: pointer("ada@example.test"), EmailVerified: true,
	})
	require.NoError(t, err)
	method := methodRow.ID
	_, err = f.q.CreateAuthSession(ctx, db.CreateAuthSessionParams{
		TokenHash: []byte("session-to-delete"), UserID: user.ID, IdentityID: method,
		ExpiresAt: time.Now().Add(time.Hour),
	})
	require.NoError(t, err)
	p := identity.Principal{Kind: identity.Human, UserID: user.ID, SessionID: uuid.New(), IdentityID: method}

	require.NoError(t, f.svc.DeleteAccount(ctx, p))
	_, err = f.q.GetUser(ctx, user.ID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	assert.False(t, exists(t, f.pool, `SELECT 1 FROM user_identities WHERE id = $1`, method))
	assert.False(t, exists(t, f.pool, `SELECT 1 FROM auth_sessions WHERE user_id = $1`, user.ID))
	assert.True(t, exists(t, f.pool, `SELECT 1 FROM audit_log WHERE action = 'user.delete' AND actor_id = $1`, user.ID.String()))

	other, err := f.q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Elsewhere"})
	require.NoError(t, err)
	_, err = f.q.CreateUserIdentity(ctx, db.CreateUserIdentityParams{
		UserID: other.ID, Issuer: "https://issuer.example", Subject: "released-method",
		ProviderKind: "oidc", Email: pointer("elsewhere@example.test"), EmailVerified: true,
	})
	require.NoError(t, err, "deleting the account releases its methods for another account")
}

func TestIntegrationDeletingAnAccountWithAMembershipIsRefused(t *testing.T) {
	f := newMethodFixture(t)
	ctx := context.Background()
	user, err := f.q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada"})
	require.NoError(t, err)
	method := addIdentity(t, f.q, user.ID, "ada@example.test", true)
	workspace, err := f.q.CreateTenant(ctx, "acme")
	require.NoError(t, err)
	_, err = f.q.CreateMember(ctx, db.CreateMemberParams{TenantID: workspace.ID, UserID: user.ID, Role: "owner"})
	require.NoError(t, err)
	p := identity.Principal{Kind: identity.Human, UserID: user.ID, SessionID: uuid.New(), IdentityID: method}

	require.ErrorIs(t, f.svc.DeleteAccount(ctx, p), me.ErrAccountNotEmpty)
	assert.True(t, exists(t, f.pool, `SELECT 1 FROM users WHERE id = $1`, user.ID))
}

func TestIntegrationDeletingAnAccountThatApprovedAnAppIsRefused(t *testing.T) {
	f := newMethodFixture(t)
	ctx := context.Background()
	user, err := f.q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada"})
	require.NoError(t, err)
	method := addIdentity(t, f.q, user.ID, "ada@example.test", true)
	workspace, err := f.q.CreateTenant(ctx, "acme")
	require.NoError(t, err)
	app, err := f.q.CreateAppClient(ctx, db.CreateAppClientParams{
		ClientID: "acme-app", DisplayName: "Acme", HomepageUrl: "https://acme.example", Scopes: []string{"tenant.read"},
	})
	require.NoError(t, err)
	installation, err := f.q.CreateInstallation(ctx, db.CreateInstallationParams{
		AppClientID: app.ID, TenantID: workspace.ID, GrantedScopes: []string{"tenant.read"}, ApprovedBy: user.ID,
		ApprovedIdentityID: &method,
	})
	require.NoError(t, err)
	p := identity.Principal{Kind: identity.Human, UserID: user.ID, SessionID: uuid.New(), IdentityID: method}

	require.ErrorIs(t, f.svc.DeleteAccount(ctx, p), me.ErrAccountNotEmpty)
	_, err = f.q.RevokeInstallation(ctx, db.RevokeInstallationParams{ID: installation.ID, TenantID: workspace.ID})
	require.NoError(t, err)
	require.ErrorIs(t, f.svc.DeleteAccount(ctx, p), me.ErrAccountNotEmpty, "a revoked installation stays as history")
}

func pointer(value string) *string { return &value }
