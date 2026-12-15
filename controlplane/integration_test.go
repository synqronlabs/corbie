// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package controlplane_test

import (
	"context"
	"log/slog"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/audit"
	"corbie.sh/controlplane/ippool"
	"corbie.sh/controlplane/listener"
	"corbie.sh/controlplane/recipientset"
	"corbie.sh/controlplane/relay"
	"corbie.sh/controlplane/suppression"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

// fixture is one migrated Postgres container shared by a test, with a default limit profile that
// makes quota failures observable.
type fixture struct {
	pool *pgxpool.Pool
	q    *db.Queries
	tx   api.TxRunner
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	pool := testutil.NewPostgresPool(t)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	f := fixture{pool: pool, q: db.New(pool), tx: tx}
	f.defaultProfile(t)
	return f
}

// defaultProfile narrows the seeded default limit profile: one submission and one MTA listener,
// ten recipient sets, and unlimited everything else, so quota failures are observable.
func (f fixture) defaultProfile(t *testing.T) {
	t.Helper()
	_, err := f.pool.Exec(context.Background(), `
		UPDATE limit_profile_limits
		SET max_submission_listeners = 1, max_mta_listeners = 1, max_domains = -1,
			max_inbound_routes = -1, max_listener_credentials = -1,
			max_listener_credentials_per_listener = -1,
			max_webhook_subscriptions_per_listener = -1, max_smtp_relays = -1,
			max_storage_integrations = -1, max_auto_reply_templates = -1,
			max_manual_tenant_suppressions = -1, max_recipient_sets = 10,
			max_recipient_set_members = 1000, max_recipient_set_members_per_set = 100,
			max_dedicated_ip_leases = -1, max_dedicated_ip_addresses = -1
		WHERE profile_id = (SELECT id FROM limit_profiles WHERE is_default)`)
	require.NoError(t, err)
}

func (f fixture) workspace(t *testing.T, slug string) tenant.Tenant {
	t.Helper()
	row, err := f.q.CreateTenant(context.Background(), slug)
	require.NoError(t, err)
	return tenant.Tenant{ID: row.ID, Slug: row.Slug, State: tenant.Active}
}

func TestIntegrationListenerQuotaAndTenantScope(t *testing.T) {
	f := newFixture(t)
	svc, err := listener.NewService(listener.Options{
		Store: f.q, Tx: f.tx, Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	ctx := context.Background()
	acme, other := f.workspace(t, "acme"), f.workspace(t, "other")

	created, err := svc.Create(ctx, acme, listener.CreateInput{
		DisplayName: "Submission", ListenerType: "submission", StreamType: "transactional",
	})
	require.NoError(t, err)

	_, err = svc.Create(ctx, acme, listener.CreateInput{
		DisplayName: "Second", ListenerType: "submission", StreamType: "transactional",
	})
	require.ErrorIs(t, err, listener.ErrQuotaExceeded, "the workspace limit is one submission listener")

	otherListener, err := svc.Create(ctx, other, listener.CreateInput{
		DisplayName: "Submission", ListenerType: "submission", StreamType: "transactional",
	})
	require.NoError(t, err, "another workspace has its own quota")

	page, err := listener.ParsePage(acme, listener.Filter{}, 10, "")
	require.NoError(t, err)
	rows, err := svc.List(ctx, acme, listener.Filter{}, page)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, created.ID, rows[0].ID)
	assert.NotEqual(t, otherListener.ID, rows[0].ID, "another workspace's listener is not listed")
}

// The convergence pass ensures exactly the listeners whose setting is on, in every workspace, and
// removes only the consumers whose listener is gone: a disabled listener keeps its consumer.
func TestIntegrationListenerConvergenceMatchesPostgres(t *testing.T) {
	f := newFixture(t)
	consumers := &convergedConsumers{existing: map[uuid.UUID]bool{}}
	svc, err := listener.NewService(listener.Options{
		Store: f.q, Tx: f.tx, Notifications: consumers, Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	ctx := context.Background()
	acme, other := f.workspace(t, "acme"), f.workspace(t, "other")

	create := func(ws tenant.Tenant, name, kind string) uuid.UUID {
		row, err := svc.Create(ctx, ws, listener.CreateInput{DisplayName: name, ListenerType: kind, StreamType: "transactional"})
		require.NoError(t, err)
		return row.ID
	}
	acmeOn, acmeOff := create(acme, "Submission", "submission"), create(acme, "Inbound", "mta")
	otherOn := create(other, "Submission", "submission")
	for _, enable := range []struct {
		ws tenant.Tenant
		id uuid.UUID
	}{{acme, acmeOn}, {other, otherOn}} {
		_, err := svc.SetNotifications(ctx, enable.ws, enable.id, true)
		require.NoError(t, err)
	}
	deleted := uuid.New()
	consumers.ensured = nil
	consumers.existing = map[uuid.UUID]bool{acmeOff: true, deleted: true}

	summary, err := svc.ConvergeNotificationConsumers(ctx)
	require.NoError(t, err)
	assert.Equal(t, listener.Convergence{Enabled: 2, Ensured: 2, Pruned: 1}, summary)
	assert.ElementsMatch(t, []uuid.UUID{acmeOn, otherOn}, consumers.ensured)
	assert.Equal(t, []uuid.UUID{deleted}, consumers.removed, "a disabled listener keeps its consumer")
}

// convergedConsumers holds the consumers that exist and records what is ensured and removed.
type convergedConsumers struct {
	existing map[uuid.UUID]bool
	ensured  []uuid.UUID
	removed  []uuid.UUID
}

func (c *convergedConsumers) EnsureListenerConsumer(_ context.Context, _, listenerID uuid.UUID) error {
	c.ensured = append(c.ensured, listenerID)
	return nil
}

func (c *convergedConsumers) DeleteListenerConsumer(_ context.Context, listenerID uuid.UUID) error {
	c.removed = append(c.removed, listenerID)
	return nil
}

func (c *convergedConsumers) ListenerConsumers(context.Context) (map[uuid.UUID]bool, error) {
	return c.existing, nil
}

func TestIntegrationRecipientSetPaginationAndTenantScope(t *testing.T) {
	f := newFixture(t)
	svc, err := recipientset.NewService(recipientset.Options{Store: f.q, Tx: f.tx})
	require.NoError(t, err)
	ctx := context.Background()
	acme, other := f.workspace(t, "acme"), f.workspace(t, "other")

	for _, ref := range []string{"set-c", "set-a", "set-b"} {
		_, err := svc.Create(ctx, acme, recipientset.CreateInput{SetRef: ref})
		require.NoError(t, err)
	}

	page, err := recipientset.ParsePage(acme, recipientset.Filter{}, 2, "")
	require.NoError(t, err)
	first, tokens, err := api.Paginate(mustList(t, svc, ctx, acme, page), page, func(row db.RecipientSet) []string {
		return []string{row.SetRef}
	})
	require.NoError(t, err)
	require.Len(t, first, 2)
	require.NotEmpty(t, tokens.Next)

	next, err := recipientset.ParsePage(acme, recipientset.Filter{}, 2, tokens.Next)
	require.NoError(t, err)
	second, _, err := api.Paginate(mustList(t, svc, ctx, acme, next), next, func(row db.RecipientSet) []string {
		return []string{row.SetRef}
	})
	require.NoError(t, err)
	require.Len(t, second, 1)
	assert.Equal(t, "set-c", second[0].SetRef, "pages continue in set_ref order")

	_, err = svc.Get(ctx, other, "set-a")
	require.ErrorIs(t, err, recipientset.ErrNotFound, "another workspace's set is not found")
}

func mustList(t *testing.T, svc *recipientset.Service, ctx context.Context, workspace tenant.Tenant, page api.Page) []db.RecipientSet {
	t.Helper()
	rows, err := svc.List(ctx, workspace, recipientset.Filter{}, page)
	require.NoError(t, err)
	return rows
}

type relaySecrets struct{}

func (relaySecrets) PutSMTPRelay(_ context.Context, _ uuid.UUID, ref string, _ secrets.SMTPRelaySecret) (string, error) {
	return ref + "#v=1", nil
}

func (relaySecrets) GetSMTPRelay(context.Context, uuid.UUID, string) (secrets.SMTPRelaySecret, error) {
	return secrets.SMTPRelaySecret{Host: "smtp.example.com", Port: 587}, nil
}

func (relaySecrets) DeleteSMTPRelay(context.Context, uuid.UUID, string) error { return nil }

func TestIntegrationRelayCreateAndTenantScope(t *testing.T) {
	f := newFixture(t)
	svc, err := relay.NewService(relay.Options{
		Store: f.q, Tx: f.tx, Secrets: relaySecrets{}, Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	ctx := context.Background()
	acme, other := f.workspace(t, "acme"), f.workspace(t, "other")

	created, err := svc.Create(ctx, acme, relay.CreateInput{
		RelayRef: "primary", DisplayName: "Primary", Host: "smtp.example.com", Port: 587,
		Username: "user", Password: "secret",
	})
	require.NoError(t, err)

	page, err := relay.ParsePage(acme, 10, "")
	require.NoError(t, err)
	rows, err := svc.List(ctx, acme, page)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, created.ID, rows[0].ID)

	page, err = relay.ParsePage(other, 10, "")
	require.NoError(t, err)
	rows, err = svc.List(ctx, other, page)
	require.NoError(t, err)
	assert.Empty(t, rows, "another workspace's relay is not listed")
}

func TestIntegrationIPPoolCreateAndList(t *testing.T) {
	f := newFixture(t)
	svc, err := ippool.NewService(ippool.Options{Store: f.q, Tx: f.tx})
	require.NoError(t, err)
	ctx := context.Background()

	created, err := svc.CreatePool(ctx, ippool.PoolInput{
		Name: "outbound-a", StreamType: "transactional",
	})
	require.NoError(t, err)

	page, err := api.ParsePage(10, "", "pools", 2, false)
	require.NoError(t, err)
	rows, err := svc.ListPools(ctx, page)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, created.ID, rows[0].ID)
}

func TestIntegrationAuditListIsTenantScoped(t *testing.T) {
	f := newFixture(t)
	svc, err := audit.NewService(audit.Options{Store: f.q})
	require.NoError(t, err)
	ctx := context.Background()
	acme, other := f.workspace(t, "acme"), f.workspace(t, "other")

	for _, workspace := range []tenant.Tenant{acme, other} {
		_, err := f.q.CreateAuditLog(ctx, db.CreateAuditLogParams{
			TenantID: api.PgUUID(&workspace.ID), ActorID: "actor", ActorKind: "human",
			Action: "test.event", ResourceType: "test", Status: "success", Details: []byte(`{}`),
		})
		require.NoError(t, err)
	}

	page, err := api.ParsePage(10, "", "audit", 2, true)
	require.NoError(t, err)
	rows, err := svc.ListAudit(ctx, acme, audit.Filter{}, page)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, acme.ID, *rows[0].TenantID)
}

func TestIntegrationSuppressionCreateAndTenantScope(t *testing.T) {
	f := newFixture(t)
	svc, err := suppression.NewService(suppression.Options{Store: f.q, Tx: f.tx})
	require.NoError(t, err)
	ctx := context.Background()
	acme, other := f.workspace(t, "acme"), f.workspace(t, "other")

	created, err := svc.CreateTenant(ctx, acme, "Person@Example.com", nil)
	require.NoError(t, err)
	assert.Equal(t, "person@example.com", created.EmailAddress)

	page, err := suppression.ParseTenantPage(acme, suppression.Filter{}, 10, "")
	require.NoError(t, err)
	rows, err := svc.ListTenant(ctx, acme, suppression.Filter{}, page)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, created.EmailAddress, rows[0].EmailAddress)

	page, err = suppression.ParseTenantPage(other, suppression.Filter{}, 10, "")
	require.NoError(t, err)
	rows, err = svc.ListTenant(ctx, other, suppression.Filter{}, page)
	require.NoError(t, err)
	assert.Empty(t, rows, "another workspace's suppression is not listed")
}
