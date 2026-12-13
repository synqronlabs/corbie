// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package invite_test

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/invite"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

type fixture struct {
	svc       *invite.Service
	q         *db.Queries
	pool      *pgxpool.Pool
	workspace tenant.Tenant
	owner     identity.Principal
	now       *time.Time
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	now := time.Now()
	f := fixture{q: q, pool: pool, now: &now}
	f.svc, err = invite.NewService(invite.Options{Store: q, Tx: tx, Now: func() time.Time { return *f.now }})
	require.NoError(t, err)
	row, err := q.CreateTenant(ctx, "acme")
	require.NoError(t, err)
	f.workspace = tenant.Tenant{ID: row.ID, Slug: row.Slug, State: tenant.Active}
	f.owner = f.person(t, "owner@example.com", true)
	_, err = q.CreateMember(ctx, db.CreateMemberParams{TenantID: row.ID, UserID: f.owner.UserID, Role: "owner"})
	require.NoError(t, err)
	f.owner.Role = identity.RoleOwner
	return f
}

// person signs a user in with an identity reporting email, verified or not.
func (f fixture) person(t *testing.T, email string, verified bool) identity.Principal {
	t.Helper()
	ctx := context.Background()
	user, err := f.q.CreateUser(ctx, db.CreateUserParams{DisplayName: email})
	require.NoError(t, err)
	id, err := f.q.CreateUserIdentity(ctx, db.CreateUserIdentityParams{
		UserID: user.ID, Issuer: "https://issuer.example", Subject: uuid.New().String(), ProviderKind: "oidc", Email: &email, EmailVerified: verified,
	})
	require.NoError(t, err)
	return identity.Principal{Kind: identity.Human, UserID: user.ID, IdentityID: id.ID}
}

// addIdentity links another provider identity, reporting email, to the user.
func (f fixture) addIdentity(t *testing.T, userID uuid.UUID, email string, verified bool) uuid.UUID {
	t.Helper()
	id, err := f.q.CreateUserIdentity(context.Background(), db.CreateUserIdentityParams{
		UserID: userID, Issuer: "https://issuer.example", Subject: uuid.New().String(),
		ProviderKind: "oidc", Email: &email, EmailVerified: verified,
	})
	require.NoError(t, err)
	return id.ID
}

// send mints the invite's mail token the way the system mail sender does, so
// these tests exercise the acceptance in isolation from the queue. It returns
// the token the mail would carry.
func (f fixture) send(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	job, err := f.q.ClaimNextSystemMailJob(ctx, pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true})
	require.NoError(t, err)
	require.Equal(t, invite.MailKind, job.Kind)
	assert.NotContains(t, string(job.Payload), "cbi_", "the queued mail carries no token")
	token, hash, err := identity.NewToken(identity.PrefixInvite)
	require.NoError(t, err)
	_, err = f.q.SetSystemMailJobToken(ctx, db.SetSystemMailJobTokenParams{
		TokenHash: hash, TokenExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(invite.Lifetime), Valid: true}, ID: job.ID, AttemptCount: job.AttemptCount,
	})
	require.NoError(t, err)
	return token
}

func TestIntegrationAVerifiedInviteeJoinsOnce(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	inv, err := f.svc.Create(ctx, f.workspace, f.owner, "Bob@Example.COM", identity.RoleOperator)
	require.NoError(t, err)
	assert.Equal(t, "Bob@example.com", inv.Email)
	token := f.send(t)

	bob := f.person(t, "bob@example.com", true)
	accepted, err := f.svc.Accept(ctx, bob, token)
	require.NoError(t, err)
	assert.Equal(t, invite.Joined, accepted.Outcome)
	assert.Equal(t, "acme", accepted.Slug)
	role, err := f.q.GetMemberRole(ctx, db.GetMemberRoleParams{TenantID: f.workspace.ID, UserID: bob.UserID})
	require.NoError(t, err)
	assert.Equal(t, "operator", role)

	_, err = f.svc.Accept(ctx, f.person(t, "eve@example.com", true), token)
	require.ErrorIs(t, err, invite.ErrNotFound, "a token is single-use")

	var actor string
	require.NoError(t, f.pool.QueryRow(ctx, `SELECT actor_id FROM audit_log WHERE action = 'invite.accept'`).Scan(&actor))
	assert.Equal(t, bob.UserID.String(), actor, "the audit log records who accepted")
}

func TestIntegrationAnUnverifiedAcceptanceWaitsForConfirmation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	inv, err := f.svc.Create(ctx, f.workspace, f.owner, "carol@example.com", identity.RoleAdmin)
	require.NoError(t, err)
	carol := f.person(t, "carol@other.example", true)
	accepted, err := f.svc.Accept(ctx, carol, f.send(t))
	require.NoError(t, err)
	assert.Equal(t, invite.Awaiting, accepted.Outcome, "another verified address does not match")
	_, err = f.q.GetMemberRole(ctx, db.GetMemberRoleParams{TenantID: f.workspace.ID, UserID: carol.UserID})
	require.Error(t, err, "not a member until confirmed")

	member, err := f.svc.Confirm(ctx, f.workspace, f.owner, inv.ID)
	require.NoError(t, err)
	assert.Equal(t, carol.UserID, member.UserID)
	assert.Equal(t, "admin", member.Role)
	_, err = f.svc.Confirm(ctx, f.workspace, f.owner, inv.ID)
	require.ErrorIs(t, err, invite.ErrNotAwaiting)
}

func TestIntegrationAcceptanceMatchesALinkedVerifiedIdentity(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	_, err := f.svc.Create(ctx, f.workspace, f.owner, "carol@example.com", identity.RoleAdmin)
	require.NoError(t, err)
	carol := f.person(t, "carol@other.example", true)
	matched := f.addIdentity(t, carol.UserID, "carol@example.com", true)

	accepted, err := f.svc.Accept(ctx, carol, f.send(t))
	require.NoError(t, err)
	assert.Equal(t, invite.Joined, accepted.Outcome, "a linked verified identity joins without confirmation")
	role, err := f.q.GetMemberRole(ctx, db.GetMemberRoleParams{TenantID: f.workspace.ID, UserID: carol.UserID})
	require.NoError(t, err)
	assert.Equal(t, "admin", role)

	var identityDetail string
	require.NoError(t, f.pool.QueryRow(ctx, `SELECT details->>'identity_id' FROM audit_log WHERE action = 'invite.accept'`).Scan(&identityDetail))
	assert.Equal(t, matched.String(), identityDetail, "the audit row names the identity that matched, not the session identity")
}

func TestIntegrationInvitesKeepTheirRules(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	admin := f.person(t, "admin@example.com", true)
	admin.Role = identity.RoleAdmin
	_, err := f.svc.Create(ctx, f.workspace, admin, "x@example.com", identity.RoleOwner)
	require.ErrorIs(t, err, invite.ErrOwnerOnly, "only an owner invites an owner")
	var invalid *api.ValidationError
	_, err = f.svc.Create(ctx, f.workspace, f.owner, "Not An Address <x@example.com>", identity.RoleOperator)
	require.ErrorAs(t, err, &invalid)

	revoked, err := f.svc.Create(ctx, f.workspace, f.owner, "dave@example.com", identity.RoleOperator)
	require.NoError(t, err)
	token := f.send(t)
	require.NoError(t, f.svc.Revoke(ctx, f.workspace, f.owner, revoked.ID))
	_, err = f.svc.Accept(ctx, f.person(t, "dave@example.com", true), token)
	require.ErrorIs(t, err, invite.ErrNotFound, "revoking makes a sent link useless")
	require.ErrorIs(t, f.svc.Revoke(ctx, f.workspace, f.owner, revoked.ID), invite.ErrNotFound)

	_, err = f.svc.Create(ctx, f.workspace, f.owner, "erin@example.com", identity.RoleOperator)
	require.NoError(t, err)
	token = f.send(t)
	*f.now = f.now.Add(invite.Lifetime)
	_, err = f.svc.Accept(ctx, f.person(t, "erin@example.com", true), token)
	require.ErrorIs(t, err, invite.ErrNotFound, "an invite expires")

	*f.now = time.Now()
	_, err = f.svc.Create(ctx, f.workspace, f.owner, "owner@example.com", identity.RoleAdmin)
	require.NoError(t, err)
	_, err = f.svc.Accept(ctx, f.owner, f.send(t))
	require.ErrorIs(t, err, invite.ErrAlreadyMember)

	page, err := api.ParsePage(10, "", "invites", 2, false)
	require.NoError(t, err)
	listed, err := f.svc.List(ctx, f.workspace, page)
	require.NoError(t, err)
	assert.Len(t, listed, 3)
	assert.Equal(t, "revoked", invite.Status(listed[2], *f.now))
}
