// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package me_test

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/me"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

func TestIntegrationAWorkspaceIsCreatedWithItsFirstOwner(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	svc, err := me.NewService(me.Options{Store: q, Tx: tx, Mail: me.MailSettings{
		Enabled:          true,
		SupportAddress:   "support@example.test",
		SiteBaseURL:      "https://site.example.test",
		DashboardBaseURL: "https://app.example.test",
	}})
	require.NoError(t, err)
	email := "ada@example.test"
	user, err := q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada", Email: &email})
	require.NoError(t, err)
	identityRow, err := q.CreateUserIdentity(ctx, db.CreateUserIdentityParams{
		UserID: user.ID, Issuer: "https://issuer.example", Subject: uuid.New().String(),
		ProviderKind: "oidc", Email: &email, EmailVerified: true,
	})
	require.NoError(t, err)
	p := identity.Principal{Kind: identity.Human, UserID: user.ID, SessionID: uuid.New(), IdentityID: identityRow.ID}

	created, err := svc.CreateWorkspace(ctx, p, "acme")
	require.NoError(t, err)
	assert.Equal(t, tenant.Active, created.State)
	_, err = svc.CreateWorkspace(ctx, p, "acme")
	require.ErrorIs(t, err, tenant.ErrSlugTaken)

	jobs, err := q.ListSystemMailJobsForTenant(ctx, db.ListSystemMailJobsForTenantParams{
		TenantID: &created.ID, RowLimit: 10,
	})
	require.NoError(t, err)
	require.Len(t, jobs, 1, "creating a workspace queues one welcome message")
	assert.Equal(t, "workspace_welcome", jobs[0].Kind)
	assert.Equal(t, "ada@example.test", jobs[0].Recipient)

	_, err = q.CreateInvite(ctx, db.CreateInviteParams{
		TenantID: created.ID, Role: "operator", Email: "ada@example.test",
		InvitedBy: &user.ID, ExpiresAt: time.Now().Add(24 * time.Hour),
	})
	require.NoError(t, err, "an invite addressed to the user's email")
	_, err = q.CreateInvite(ctx, db.CreateInviteParams{
		TenantID: created.ID, Role: "operator", Email: "someone-else@example.test",
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})
	require.NoError(t, err, "an invite for another address")

	got, err := svc.Get(ctx, p)
	require.NoError(t, err)
	assert.Equal(t, "Ada", got.User.DisplayName)
	require.Len(t, got.Memberships, 1, "the failed creation left nothing behind")
	assert.Equal(t, "acme", got.Memberships[0].Slug)
	assert.Equal(t, "owner", got.Memberships[0].Role)
	require.Len(t, got.Invites, 1, "only the invite addressed to the user's email is shown")
	assert.Equal(t, "acme", got.Invites[0].Slug)
	assert.Equal(t, "operator", got.Invites[0].Role)

	require.NoError(t, svc.SignOut(ctx, p))
	var actor, action, resource string
	require.NoError(t, pool.QueryRow(ctx, `SELECT actor_id, action, resource_id FROM audit_log WHERE action = 'session.sign_out'`).Scan(&actor, &action, &resource))
	assert.Equal(t, user.ID.String(), actor)
	assert.Equal(t, p.SessionID.String(), resource)
}

func TestIntegrationInvitesMatchEveryVerifiedIdentityEmail(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	svc, err := me.NewService(me.Options{Store: q, Tx: testTx(t, pool)})
	require.NoError(t, err)
	tenantRow, err := q.CreateTenant(ctx, "acme")
	require.NoError(t, err)

	user, err := q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada"})
	require.NoError(t, err)
	addIdentity(t, q, user.ID, "one@example.test", true)
	addIdentity(t, q, user.ID, "two@example.test", true)
	addIdentity(t, q, user.ID, "three@example.test", false)
	for _, email := range []string{"one@example.test", "two@example.test", "three@example.test"} {
		_, err = q.CreateInvite(ctx, db.CreateInviteParams{
			TenantID: tenantRow.ID, Role: "operator", Email: email,
			ExpiresAt: time.Now().Add(time.Hour),
		})
		require.NoError(t, err)
	}
	p := identity.Principal{Kind: identity.Human, UserID: user.ID, SessionID: uuid.New()}
	got, err := svc.Get(ctx, p)
	require.NoError(t, err)
	require.Len(t, got.Invites, 2, "both verified addresses match, and the unverified one does not")

	unverified, err := q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Eve"})
	require.NoError(t, err)
	addIdentity(t, q, unverified.ID, "four@example.test", false)
	_, err = q.CreateInvite(ctx, db.CreateInviteParams{
		TenantID: tenantRow.ID, Role: "operator", Email: "four@example.test",
		ExpiresAt: time.Now().Add(time.Hour),
	})
	require.NoError(t, err)
	got, err = svc.Get(ctx, identity.Principal{Kind: identity.Human, UserID: unverified.ID, SessionID: uuid.New()})
	require.NoError(t, err)
	assert.Empty(t, got.Invites, "an unverified identity email never matches")
}

func addIdentity(t *testing.T, q *db.Queries, userID uuid.UUID, email string, verified bool) uuid.UUID {
	t.Helper()
	row, err := q.CreateUserIdentity(context.Background(), db.CreateUserIdentityParams{
		UserID: userID, Issuer: "https://issuer.example", Subject: uuid.New().String(),
		ProviderKind: "oidc", Email: &email, EmailVerified: verified,
	})
	require.NoError(t, err)
	return row.ID
}

func testTx(t *testing.T, pool *pgxpool.Pool) api.TxRunner {
	t.Helper()
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	return tx
}
