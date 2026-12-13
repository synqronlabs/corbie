// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package scheduler

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/invite"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/systemmail"
	"corbie.sh/testutil"
)

// TestIntegrationAMailedInviteIsAcceptedEndToEnd is T20b's done criterion: an
// owner invites an address, the real sender claims the queued job, mints the
// token, renders the invite, and the mailed token is accepted as a membership.
// Only the SMTP hop is faked; the queue, the token, the render, and the
// acceptance are the production code.
func TestIntegrationAMailedInviteIsAcceptedEndToEnd(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	queries := db.New(pool)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)

	row, err := queries.CreateTenant(ctx, "acme")
	require.NoError(t, err)
	workspace := tenant.Tenant{ID: row.ID, Slug: row.Slug, State: tenant.Active}
	owner := newPerson(t, queries, "owner@example.com", true)
	_, err = queries.CreateMember(ctx, db.CreateMemberParams{TenantID: row.ID, UserID: owner.UserID, Role: string(identity.RoleOwner)})
	require.NoError(t, err)
	owner.Role = identity.RoleOwner

	invites, err := invite.NewService(invite.Options{Store: queries, Tx: tx, Now: time.Now})
	require.NoError(t, err)
	created, err := invites.Create(ctx, workspace, owner, "bob@example.com", identity.RoleOperator)
	require.NoError(t, err)
	require.Equal(t, "pending", created.Status)

	transport := &integrationTransport{}
	service := New(slog.New(slog.DiscardHandler), Options{
		Queries:  queries,
		TxRunner: tx,
		PlatformMail: PlatformMailSettings{
			Enabled:             true,
			Transport:           transport,
			FromAddress:         "notify@example.test",
			ReplyToAddress:      "replies@example.test",
			SupportAddress:      "support@example.test",
			SiteBaseURL:         "https://site.example.test",
			DashboardBaseURL:    "https://app.example.test",
			ConfirmationBaseURL: "https://app.example.test/verify-forwarding-destination",
		},
	})

	for service.processNextSystemMailJob(ctx) {
	}

	require.Len(t, transport.deliveries, 1, "one invite, one message")
	delivery := transport.deliveries[0]
	require.Equal(t, string(systemmail.KindWorkspaceInvite), delivery.Kind)
	require.Equal(t, "bob@example.com", delivery.Recipient)
	require.Contains(t, delivery.Subject, "acme")
	require.Contains(t, delivery.Text, "operator")

	token := mailedToken(t, delivery.Text)
	require.True(t, identity.HasPrefix(token, identity.PrefixInvite), "the mailed link carries an invite token")

	job, err := queries.GetSystemMailJobByTokenHash(ctx, identity.HashToken(token))
	require.NoError(t, err, "the sender kept the token's hash on the job")
	assert.Equal(t, "sent", job.Status)

	bob := newPerson(t, queries, "bob@example.com", true)
	accepted, err := invites.Accept(ctx, bob, token)
	require.NoError(t, err)
	assert.Equal(t, invite.Joined, accepted.Outcome)
	assert.Equal(t, "acme", accepted.Slug)
	role, err := queries.GetMemberRole(ctx, db.GetMemberRoleParams{TenantID: row.ID, UserID: bob.UserID})
	require.NoError(t, err)
	assert.Equal(t, "operator", role)
}

// newPerson signs a user in with an identity reporting email, verified or not.
func newPerson(t *testing.T, queries *db.Queries, email string, verified bool) identity.Principal {
	t.Helper()
	ctx := context.Background()
	user, err := queries.CreateUser(ctx, db.CreateUserParams{DisplayName: email})
	require.NoError(t, err)
	id, err := queries.CreateUserIdentity(ctx, db.CreateUserIdentityParams{
		UserID: user.ID, Issuer: "https://issuer.example", Subject: uuid.New().String(), ProviderKind: "oidc", Email: &email, EmailVerified: verified,
	})
	require.NoError(t, err)
	return identity.Principal{Kind: identity.Human, UserID: user.ID, IdentityID: id.ID}
}

// mailedToken reads the token out of the rendered invite's link.
func mailedToken(t *testing.T, text string) string {
	t.Helper()
	const marker = "#token="
	index := strings.Index(text, marker)
	require.GreaterOrEqual(t, index, 0, "the invite text carries no token")
	token := text[index+len(marker):]
	if end := strings.IndexAny(token, " \r\n"); end >= 0 {
		token = token[:end]
	}
	require.NotEmpty(t, token)
	return token
}

// integrationTransport records what the sender submits instead of connecting.
type integrationTransport struct {
	deliveries []systemmail.Delivery
}

func (t *integrationTransport) Deliver(_ context.Context, delivery systemmail.Delivery) error {
	t.deliveries = append(t.deliveries, delivery)
	return nil
}
