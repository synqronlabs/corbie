//go:build integration

package me_test

import (
	"context"
	"testing"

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

type revoker struct{ revoked []uuid.UUID }

func (r *revoker) Revoke(_ context.Context, id uuid.UUID) error {
	r.revoked = append(r.revoked, id)
	return nil
}

func TestIntegrationAWorkspaceIsCreatedWithItsFirstOwner(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	sessions := &revoker{}
	svc, err := me.NewService(q, tx, sessions, me.MailSettings{
		Enabled:          true,
		SupportAddress:   "support@example.test",
		SiteBaseURL:      "https://site.example.test",
		DashboardBaseURL: "https://app.example.test",
	})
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

	got, err := svc.Get(ctx, p)
	require.NoError(t, err)
	assert.Equal(t, "Ada", got.User.DisplayName)
	require.Len(t, got.Memberships, 1, "the failed creation left nothing behind")
	assert.Equal(t, "acme", got.Memberships[0].Slug)
	assert.Equal(t, "owner", got.Memberships[0].Role)

	require.NoError(t, svc.SignOut(ctx, p))
	assert.Equal(t, []uuid.UUID{p.SessionID}, sessions.revoked)
}
