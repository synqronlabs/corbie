// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package postgres_test

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

func TestIntegrationGetTenantHoldsReadsEachScope(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	newTenant := func(slug string) uuid.UUID {
		var id uuid.UUID
		require.NoError(t, pool.QueryRow(ctx, `INSERT INTO tenants (slug) VALUES ($1) RETURNING id`, slug).Scan(&id))
		return id
	}
	hold := func(tenantID uuid.UUID, scope, owner string) {
		_, err := pool.Exec(ctx, `INSERT INTO tenant_holds (tenant_id, scope, owner, reason, set_by)
			VALUES ($1, $2, $3, 'test', 'operator')`, tenantID, scope, owner)
		require.NoError(t, err)
	}

	free := newTenant("free")
	outbound := newTenant("outbound")
	hold(outbound, "outbound", "abuse")
	both := newTenant("both")
	hold(both, "access", "operator")
	hold(both, "access", "cloud")
	hold(both, "outbound", "cloud")

	for _, tc := range []struct {
		name   string
		tenant uuid.UUID
		want   db.GetTenantHoldsRow
	}{
		{"no hold", free, db.GetTenantHoldsRow{}},
		{"outbound only", outbound, db.GetTenantHoldsRow{Outbound: true}},
		{"both scopes, two owners of one", both, db.GetTenantHoldsRow{Access: true, Outbound: true}},
		{"unknown tenant", uuid.New(), db.GetTenantHoldsRow{}},
	} {
		got, err := q.GetTenantHolds(ctx, tc.tenant)
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.want, got, tc.name)
	}

	tenant, err := q.GetTenant(ctx, free)
	require.NoError(t, err)
	assert.Equal(t, "free", tenant.Slug)
}

func TestIntegrationTenantAccessHeldBySlugReadsOnlyAccess(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	for _, slug := range []string{"free", "outbound", "held"} {
		_, err := pool.Exec(ctx, `INSERT INTO tenants (slug) VALUES ($1)`, slug)
		require.NoError(t, err)
	}
	for slug, scope := range map[string]string{"outbound": "outbound", "held": "access"} {
		_, err := pool.Exec(ctx, `INSERT INTO tenant_holds (tenant_id, scope, owner, reason, set_by)
			SELECT id, $2, 'operator', 'test', 'operator' FROM tenants WHERE slug = $1`, slug, scope)
		require.NoError(t, err)
	}

	for slug, want := range map[string]bool{"free": false, "outbound": false, "held": true, "unknown": false} {
		got, err := q.TenantAccessHeldBySlug(ctx, slug)
		require.NoError(t, err, slug)
		assert.Equal(t, want, got, slug)
	}
}

func TestIntegrationTenantLifecycleQueries(t *testing.T) {
	ctx := context.Background()
	q := db.New(testutil.NewPostgresPool(t))

	for _, slug := range []string{"bravo", "alpha", "charlie"} {
		created, err := q.CreateTenant(ctx, slug)
		require.NoError(t, err)
		assert.Equal(t, "active", created.Status)
	}
	_, err := q.CreateTenant(ctx, "alpha")
	require.Error(t, err, "a slug is unique")

	first, err := q.ListTenantsPage(ctx, db.ListTenantsPageParams{RowLimit: 2})
	require.NoError(t, err)
	require.Len(t, first, 2)
	assert.Equal(t, []string{"alpha", "bravo"}, []string{first[0].Tenant.Slug, first[1].Tenant.Slug})
	_, err = q.UpsertTenantHold(ctx, db.UpsertTenantHoldParams{TenantID: first[1].Tenant.ID, Scope: "outbound", Owner: "operator", Reason: "r", SetBy: "operator"})
	require.NoError(t, err)
	rest, err := q.ListTenantsPage(ctx, db.ListTenantsPageParams{HasCursor: true, AfterSlug: first[0].Tenant.Slug, AfterID: first[0].Tenant.ID, RowLimit: 2})
	require.NoError(t, err)
	require.Len(t, rest, 2)
	assert.Equal(t, "bravo", rest[0].Tenant.Slug)
	assert.True(t, rest[0].OutboundHeld)
	assert.False(t, rest[0].AccessHeld)
	assert.Equal(t, "charlie", rest[1].Tenant.Slug)
	assert.False(t, rest[1].OutboundHeld)

	closed, err := q.CloseTenant(ctx, "bravo")
	require.NoError(t, err)
	assert.Equal(t, "closing", closed.Status)
	assert.True(t, closed.ClosingAt.Valid)
	_, err = q.CloseTenant(ctx, "bravo")
	require.ErrorIs(t, err, pgx.ErrNoRows, "a closed workspace is not closed again")

	got, err := q.GetTenantBySlug(ctx, "bravo")
	require.NoError(t, err)
	assert.Equal(t, closed.ID, got.ID)
}

func TestIntegrationTenantHoldWrites(t *testing.T) {
	ctx := context.Background()
	q := db.New(testutil.NewPostgresPool(t))
	tenant, err := q.CreateTenant(ctx, "held")
	require.NoError(t, err)

	set := func(owner, reason string) db.TenantHold {
		hold, err := q.UpsertTenantHold(ctx, db.UpsertTenantHoldParams{TenantID: tenant.ID, Scope: "outbound", Owner: owner, Reason: reason, SetBy: "operator"})
		require.NoError(t, err)
		return hold
	}
	set("operator", "first")
	updated := set("operator", "second")
	assert.Equal(t, "second", updated.Reason, "setting the hold again replaces its reason")
	set("abuse", "complaints")

	holds, err := q.ListTenantHolds(ctx, tenant.ID)
	require.NoError(t, err)
	require.Len(t, holds, 2, "one hold per owner")

	released, err := q.DeleteTenantHold(ctx, db.DeleteTenantHoldParams{TenantID: tenant.ID, Scope: "outbound", Owner: "operator"})
	require.NoError(t, err)
	require.Len(t, released, 1)
	released, err = q.DeleteTenantHold(ctx, db.DeleteTenantHoldParams{TenantID: tenant.ID, Scope: "outbound", Owner: "operator"})
	require.NoError(t, err)
	assert.Empty(t, released, "releasing again finds nothing")

	state, err := q.GetTenantHolds(ctx, tenant.ID)
	require.NoError(t, err)
	assert.True(t, state.Outbound, "another owner's hold stays")

	require.NoError(t, q.InsertTenantHoldEvent(ctx, db.InsertTenantHoldEventParams{
		TenantID: tenant.ID, Scope: "outbound", Owner: "abuse", Action: "released", Actor: "operator",
	}))
	all, err := q.ReleaseTenantHolds(ctx, tenant.ID)
	require.NoError(t, err)
	assert.Len(t, all, 1)
}

func TestIntegrationIdentityQueries(t *testing.T) {
	ctx := context.Background()
	q := db.New(testutil.NewPostgresPool(t))
	tenant, err := q.CreateTenant(ctx, "acme")
	require.NoError(t, err)
	email := "ada@example.com"
	user, err := q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada", Email: &email})
	require.NoError(t, err)
	identity, err := q.CreateUserIdentity(ctx, db.CreateUserIdentityParams{
		UserID: user.ID, Issuer: "https://issuer.example", Subject: "42", ProviderKind: "oidc", Email: &email, EmailVerified: true,
	})
	require.NoError(t, err)
	found, err := q.GetUserIdentityBySubject(ctx, db.GetUserIdentityBySubjectParams{Issuer: "https://issuer.example", Subject: "42"})
	require.NoError(t, err)
	assert.Equal(t, identity.ID, found.UserIdentity.ID)
	assert.Equal(t, "active", found.UserStatus)

	session, err := q.CreateAuthSession(ctx, db.CreateAuthSessionParams{
		TokenHash: []byte("session-hash"), UserID: user.ID, IdentityID: identity.ID,
		ExpiresAt: time.Now().Add(time.Hour),
	})
	require.NoError(t, err)
	require.NoError(t, q.RevokeAuthSession(ctx, session.ID))
	byHash, err := q.GetAuthSessionByTokenHash(ctx, []byte("session-hash"))
	require.NoError(t, err)
	assert.True(t, byHash.AuthSession.RevokedAt.Valid)

	_, err = q.CreateMember(ctx, db.CreateMemberParams{TenantID: tenant.ID, UserID: user.ID, Role: "owner"})
	require.NoError(t, err)
	owners, err := q.CountOwners(ctx, tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), owners)
	memberships, err := q.ListMembershipsByUser(ctx, user.ID)
	require.NoError(t, err)
	require.Len(t, memberships, 1)
	assert.Equal(t, "acme", memberships[0].Slug)
	members, err := q.ListMembersPage(ctx, db.ListMembersPageParams{TenantID: tenant.ID, RowLimit: 10})
	require.NoError(t, err)
	require.Len(t, members, 1)

	token, err := q.CreateAPIToken(ctx, db.CreateAPITokenParams{TenantID: tenant.ID, Name: "ci", TokenHash: []byte("token-hash"), Scopes: []string{"domains.read"}, CreatedBy: &user.ID})
	require.NoError(t, err)
	revoked, err := q.RevokeAPIToken(ctx, db.RevokeAPITokenParams{TenantID: tenant.ID, ID: token.ID})
	require.NoError(t, err)
	assert.Equal(t, int64(1), revoked)
	revoked, err = q.RevokeAPIToken(ctx, db.RevokeAPITokenParams{TenantID: tenant.ID, ID: token.ID})
	require.NoError(t, err)
	assert.Zero(t, revoked, "revoking twice changes nothing")
	listed, err := q.ListAPITokensPage(ctx, db.ListAPITokensPageParams{TenantID: tenant.ID, RowLimit: 10})
	require.NoError(t, err)
	assert.Empty(t, listed, "a revoked token is not listed")

	invite, err := q.CreateInvite(ctx, db.CreateInviteParams{
		TenantID: tenant.ID, Role: "operator", Email: "bob@example.com",
		ExpiresAt: time.Now().Add(time.Hour),
	})
	require.NoError(t, err)
	require.NoError(t, q.MarkInviteAwaitingConfirmation(ctx, db.MarkInviteAwaitingConfirmationParams{
		ID: invite.ID, AcceptedBy: &user.ID, AcceptedIdentityID: &identity.ID,
	}))
	locked, err := q.LockInviteByID(ctx, invite.ID)
	require.NoError(t, err)
	assert.Equal(t, "pending", locked.Status, "an acceptance awaiting confirmation stays pending")
	assert.True(t, locked.AcceptedBy != nil)
}

// An agent reports an address it declares before any pool holds it, without a day's count; that
// report must not reset the count the warmup cap reads.
func TestIntegrationReportWithoutADayKeepsTheCount(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	var agentID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO edge_agents (name, status, credential_ref) VALUES ('edge-1', 'active', 'U1') RETURNING id`).Scan(&agentID))
	address := netip.MustParseAddr("203.0.113.9")
	day := pgtype.Date{Time: time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC), Valid: true}

	_, err := q.ReportIPAddress(ctx, db.ReportIPAddressParams{
		IpAddress: address, AgentID: &agentID, SentToday: 42, SentTodayDate: day,
	})
	require.NoError(t, err)
	got, err := q.ReportIPAddress(ctx, db.ReportIPAddressParams{IpAddress: address, AgentID: &agentID})
	require.NoError(t, err)

	assert.Equal(t, int64(42), got.SentToday)
	assert.Equal(t, day, got.SentTodayDate)
}

func TestIntegrationListSuppressedRecipientsReturnsOnlyTheCallersTenantAndGlobal(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)

	newTenant := func(slug string) uuid.UUID {
		var id uuid.UUID
		require.NoError(t, pool.QueryRow(ctx, `INSERT INTO tenants (slug) VALUES ($1) RETURNING id`, slug).Scan(&id))
		return id
	}
	tenant, other := newTenant("suppression-lookup"), newTenant("suppression-other")
	_, err := pool.Exec(ctx, `INSERT INTO tenant_suppression_list
		(tenant_id, email_address, canonical_email_address, reason)
		VALUES ($1, 'tenant@example.net', 'tenant@example.net', 'bounce'),
		       ($2, 'other@example.net', 'other@example.net', 'unsubscribe')`, tenant, other)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO global_suppression_list
		(email_address, canonical_email_address, reason)
		VALUES ('global@example.net', 'global@example.net', 'spam_complaint')`)
	require.NoError(t, err)

	rows, err := q.ListSuppressedRecipients(ctx, db.ListSuppressedRecipientsParams{
		TenantID: tenant,
		CanonicalEmailAddresses: []string{
			"tenant@example.net", "global@example.net", "other@example.net", "missing@example.net",
		},
	})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.ElementsMatch(t, []string{"tenant", "global"}, []string{rows[0].Scope, rows[1].Scope})
	assert.ElementsMatch(t, []string{"tenant@example.net", "global@example.net"},
		[]string{rows[0].CanonicalEmailAddress, rows[1].CanonicalEmailAddress})
}

func TestIntegrationGeneratedTaskOutboxBacklogCountsUndispatchedRows(t *testing.T) {
	ctx := t.Context()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	tenant, err := q.CreateTenant(ctx, "outbox")
	require.NoError(t, err)
	var listenerID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO listeners (tenant_id, listener_type, stream_type, display_name) VALUES ($1, 'mta', 'transactional', 'Inbound') RETURNING id`,
		tenant.ID).Scan(&listenerID))
	insert := func(owner, status string, age time.Duration) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO smtp_generated_task_outbox
			(id, owner_service, kind, dedupe_key, task_id, source_task_id, tenant_id, listener_id, subject, task_payload, status, created_at)
			VALUES ($1, $2, 'srs_return', $3, $4, $5, $6, $7, 'smtp.egress', '\x00', $8, CURRENT_TIMESTAMP - $9::interval)`,
			uuid.New(), owner, uuid.New().String(), uuid.New(), uuid.New(), tenant.ID, listenerID, status, age.String())
		require.NoError(t, err)
	}
	insert("smtp-mta", "pending", time.Hour)
	insert("smtp-mta", "publishing", time.Minute)
	insert("smtp-mta", "published", 48*time.Hour)
	insert("smtp-egress", "pending", 72*time.Hour)

	backlog, err := q.GeneratedTaskOutboxBacklog(ctx, "smtp-mta")
	require.NoError(t, err)
	assert.EqualValues(t, 2, backlog.Pending, "pending and publishing, not published or another owner's")
	assert.InDelta(t, time.Hour.Seconds(), backlog.OldestAgeSeconds, 60)

	empty, err := q.GeneratedTaskOutboxBacklog(ctx, "nobody")
	require.NoError(t, err)
	assert.Zero(t, empty.Pending)
	assert.Zero(t, empty.OldestAgeSeconds)
}
