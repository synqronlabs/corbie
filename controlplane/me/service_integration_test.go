//go:build integration

package me_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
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
	p := identity.Principal{Kind: identity.Human, UserID: user.ID, SessionID: uuid.New()}

	created, err := svc.CreateWorkspace(ctx, p, "acme")
	require.NoError(t, err)
	assert.Equal(t, tenant.Active, created.State)
	_, err = svc.CreateWorkspace(ctx, p, "acme")
	require.ErrorIs(t, err, tenant.ErrSlugTaken)

	jobs, err := q.ListSystemMailJobsForTenant(ctx, db.ListSystemMailJobsForTenantParams{
		TenantID: pgtype.UUID{Bytes: created.ID, Valid: true}, RowLimit: 10,
	})
	require.NoError(t, err)
	require.Len(t, jobs, 1, "creating a workspace queues one welcome message")
	assert.Equal(t, "workspace_welcome", jobs[0].Kind)
	assert.Equal(t, "ada@example.test", jobs[0].Recipient)

	_, err = q.CreateInvite(ctx, db.CreateInviteParams{
		TenantID: created.ID, Role: "operator", Email: "ada@example.test",
		InvitedBy: pgtype.UUID{Bytes: user.ID, Valid: true}, ExpiresAt: time.Now().Add(24 * time.Hour),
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
