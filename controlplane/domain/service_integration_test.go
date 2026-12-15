// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package domain_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"corbie.sh/bus"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/domain"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/dns"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

type keys struct{ put []uuid.UUID }

func (k *keys) PutDKIMKeys(_ context.Context, _, domainID uuid.UUID, _ secrets.DKIMKeyPairSet) error {
	k.put = append(k.put, domainID)
	return nil
}

type records struct {
	published []string
	err       error
}

func (r *records) PublishSendingDomain(_ context.Context, rec dns.SendingDomainRecords) error {
	if r.err != nil {
		return r.err
	}
	r.published = append(r.published, rec.Token)
	return nil
}

type publisher struct{ subjects []string }

func (p *publisher) Publish(_ context.Context, subject string, _ proto.Message, _ ...bus.PublishOption) error {
	p.subjects = append(p.subjects, subject)
	return nil
}

type fixture struct {
	svc       *domain.Service
	q         *db.Queries
	pool      *pgxpool.Pool
	dns       *records
	published *publisher
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	pool := testutil.NewPostgresPool(t)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	f := fixture{q: db.New(pool), pool: pool, dns: &records{}, published: &publisher{}}
	f.svc, err = domain.NewService(domain.Options{
		Store: f.q, Tx: tx, Keys: &keys{}, DNS: f.dns, Publisher: f.published, Logger: slog.New(slog.DiscardHandler),
		DNSConfig: dns.DomainDNSConfig{PlatformZone: "Platform.Example.", RecordTTL: 300},
		KeyGen: func() (secrets.DKIMKeyPairSet, error) {
			return secrets.DKIMKeyPairSet{Selector1TXT: "a", Selector2TXT: "b"}, nil
		},
	})
	require.NoError(t, err)
	return f
}

func (f fixture) workspace(t *testing.T, slug string) tenant.Tenant {
	t.Helper()
	row, err := f.q.CreateTenant(context.Background(), slug)
	require.NoError(t, err)
	return tenant.Tenant{ID: row.ID, Slug: row.Slug, State: tenant.Active}
}

func (f fixture) jobs(t *testing.T, jobType string) int {
	t.Helper()
	var n int
	require.NoError(t, f.pool.QueryRow(context.Background(), `SELECT count(*) FROM workflow_jobs WHERE job_type = $1`, jobType).Scan(&n))
	return n
}

// routes counts the inbound routes for a domain name, whatever their verification status.
func (f fixture) routes(t *testing.T, domainName string) int {
	t.Helper()
	var n int
	require.NoError(t, f.pool.QueryRow(context.Background(), `SELECT count(*) FROM inbound_routes WHERE domain_name = $1`, domainName).Scan(&n))
	return n
}

func TestIntegrationCreatePublishesAndClaimsTheName(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme, other := f.workspace(t, "acme"), f.workspace(t, "other")

	created, outcome, err := f.svc.Create(ctx, acme, "Mail.Example.com.", "DMARC@Mail.Example.com")
	require.NoError(t, err)
	assert.Equal(t, domain.Created, outcome)
	assert.Equal(t, "mail.example.com", created.DomainName)
	assert.Equal(t, "DMARC@mail.example.com", *created.DmarcReportAddress)
	assert.Equal(t, []string{created.VerificationToken}, f.dns.published)
	assert.Equal(t, []string{"dns.verification.requested"}, f.published.subjects)

	instructions := f.svc.Instructions(created)
	require.Len(t, instructions, 4)
	assert.Equal(t, created.VerificationToken+".bounces.platform.example", instructions[0].Value)
	assert.Equal(t, "v=DMARC1; p=quarantine; rua=mailto:DMARC@mail.example.com", instructions[3].Value)

	_, _, err = f.svc.Create(ctx, acme, "mail.example.com", "")
	require.ErrorIs(t, err, domain.ErrAlreadyClaimed)
	_, _, err = f.svc.Create(ctx, other, "mail.example.com", "")
	require.ErrorIs(t, err, domain.ErrAlreadyClaimed, "another workspace cannot claim the name")

	_, err = f.svc.Get(ctx, other, created.ID)
	require.ErrorIs(t, err, domain.ErrNotFound, "another workspace's domain is not found")
	_, _, err = f.svc.Create(ctx, acme, "localhost", "")
	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
}

func TestIntegrationAnInboundOnlyDomainIsPromoted(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme := f.workspace(t, "acme")
	inbound, err := f.q.CreateInboundOnlyDomain(ctx, db.CreateInboundOnlyDomainParams{TenantID: acme.ID, DomainName: "in.example.com", VerificationToken: "vinbound"})
	require.NoError(t, err)
	assert.Empty(t, f.svc.Instructions(inbound), "an inbound-only domain needs no sending records")

	promoted, outcome, err := f.svc.Create(ctx, acme, "in.example.com", "")
	require.NoError(t, err)
	assert.Equal(t, domain.Promoted, outcome)
	assert.Equal(t, inbound.ID, promoted.ID)
	assert.True(t, promoted.SendingEnabled)
}

func TestIntegrationUnpublishedDNSIsQueued(t *testing.T) {
	f := newFixture(t)
	f.dns.err = errors.New("etcd unavailable")
	created, outcome, err := f.svc.Create(context.Background(), f.workspace(t, "acme"), "mail.example.com", "")
	require.NoError(t, err, "the domain stands when its DNS cannot be published")
	assert.Equal(t, domain.Queued, outcome)
	assert.NotEqual(t, uuid.Nil(), created.ID)
	assert.Equal(t, 1, f.jobs(t, "domain_dns_provision"))
	assert.Empty(t, f.published.subjects, "verification waits for the records")
}

func TestIntegrationReplaceAndDelete(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme := f.workspace(t, "acme")
	created, _, err := f.svc.Create(ctx, acme, "mail.example.com", "")
	require.NoError(t, err)

	updated, err := f.svc.ReplaceReportAddress(ctx, acme, created.ID, "reports@mail.example.com")
	require.NoError(t, err)
	assert.Equal(t, "reports@mail.example.com", *updated.DmarcReportAddress)
	_, err = f.svc.ReplaceReportAddress(ctx, acme, created.ID, "reports@elsewhere.example")
	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)

	inbound, err := f.q.CreateInboundOnlyDomain(ctx, db.CreateInboundOnlyDomainParams{TenantID: acme.ID, DomainName: "in.example.com", VerificationToken: "vinbound"})
	require.NoError(t, err)
	_, err = f.svc.ReplaceReportAddress(ctx, acme, inbound.ID, "")
	require.ErrorIs(t, err, domain.ErrSendingNotEnabled)

	mta, err := f.q.CreateListener(ctx, db.CreateListenerParams{TenantID: acme.ID, DisplayName: "Inbound", ListenerType: "mta", StreamType: "system"})
	require.NoError(t, err)
	_, err = f.q.CreateInboundRoute(ctx, db.CreateInboundRouteParams{TenantID: acme.ID, MtaListenerID: mta.ID, InboundVerificationToken: "vroute", DomainName: "mail.example.com"})
	require.NoError(t, err)

	require.NoError(t, f.svc.Delete(ctx, acme, created.ID))
	assert.Zero(t, f.routes(t, "mail.example.com"), "the domain's inbound route goes with it, verified or not")
	assert.Equal(t, 1, f.jobs(t, "domain_dns_deprovision"))
	require.ErrorIs(t, f.svc.Delete(ctx, acme, created.ID), domain.ErrNotFound)

	require.NoError(t, f.svc.Delete(ctx, acme, inbound.ID))
	assert.Equal(t, 1, f.jobs(t, "domain_dns_deprovision"), "an inbound-only domain has no platform records to remove")
}

func TestIntegrationSendingDomainPolicy(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme, other := f.workspace(t, "acme"), f.workspace(t, "other")
	mine, _, err := f.svc.Create(ctx, acme, "mail.example.com", "")
	require.NoError(t, err)
	theirs, _, err := f.svc.Create(ctx, other, "mail.other.example", "")
	require.NoError(t, err)
	submission, err := f.q.CreateListener(ctx, db.CreateListenerParams{TenantID: acme.ID, DisplayName: "Outbound", ListenerType: "submission", StreamType: "transactional"})
	require.NoError(t, err)
	mta, err := f.q.CreateListener(ctx, db.CreateListenerParams{TenantID: acme.ID, DisplayName: "Inbound", ListenerType: "mta", StreamType: "system"})
	require.NoError(t, err)

	grants, err := f.svc.ReplacePolicy(ctx, acme, submission.ID, []domain.Grant{{DomainID: mine.ID}})
	require.NoError(t, err)
	require.Len(t, grants, 1)
	assert.Equal(t, mine.ID, grants[0].DomainID)

	_, err = f.svc.ReplacePolicy(ctx, acme, submission.ID, []domain.Grant{{DomainID: theirs.ID}})
	require.ErrorIs(t, err, domain.ErrNotFound, "another workspace's domain cannot be granted")
	_, err = f.svc.Policy(ctx, other, submission.ID)
	require.ErrorIs(t, err, domain.ErrListenerNotFound, "another workspace's listener is not found")
	_, err = f.svc.Policy(ctx, acme, mta.ID)
	require.ErrorIs(t, err, domain.ErrNotSubmissionListener)

	page, err := domain.ParseGrantsPage(acme, mine.ID, 10, "")
	require.NoError(t, err)
	listeners, err := f.svc.ListenerGrants(ctx, acme, mine.ID, page)
	require.NoError(t, err)
	require.Len(t, listeners, 1)
	assert.Equal(t, "Outbound", listeners[0].ListenerDisplayName)
	_, err = f.svc.ListenerGrants(ctx, other, mine.ID, page)
	require.ErrorIs(t, err, domain.ErrNotFound)

	grants, err = f.svc.ReplacePolicy(ctx, acme, submission.ID, nil)
	require.NoError(t, err)
	assert.Empty(t, grants, "an empty policy removes every grant")
}

func TestIntegrationListFiltersAndPages(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme := f.workspace(t, "acme")
	for _, name := range []string{"c.example.com", "a.example.com", "b.example.org"} {
		_, _, err := f.svc.Create(ctx, acme, name, "")
		require.NoError(t, err)
	}
	search := "example.com"
	filter := domain.Filter{Search: &search}
	page, err := domain.ParsePage(acme, filter, 1, "")
	require.NoError(t, err)
	rows, err := f.svc.List(ctx, acme, filter, page)
	require.NoError(t, err)
	rows, tokens, err := api.Paginate(rows, page, func(d db.Domain) []string { return []string{d.DomainName, d.ID.String()} })
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "a.example.com", rows[0].DomainName)

	next, err := domain.ParsePage(acme, filter, 1, tokens.Next)
	require.NoError(t, err)
	rows, err = f.svc.List(ctx, acme, filter, next)
	require.NoError(t, err)
	assert.Equal(t, "c.example.com", rows[0].DomainName)

	_, err = domain.ParsePage(acme, domain.Filter{}, 1, tokens.Next)
	require.Error(t, err, "a token is bound to its filter")
}

func TestIntegrationRotateDKIMKeyNeedsAVerifiedDomainOutsideTheCooldown(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme, other := f.workspace(t, "acme"), f.workspace(t, "other")
	created, _, err := f.svc.Create(ctx, acme, "rotate.example.com", "")
	require.NoError(t, err)

	_, err = f.svc.RotateDKIMKey(ctx, other, created.ID)
	require.ErrorIs(t, err, domain.ErrNotFound, "another workspace's domain is not found")
	_, err = f.svc.RotateDKIMKey(ctx, acme, created.ID)
	require.ErrorIs(t, err, domain.ErrDKIMRotationNotAllowed, "a pending domain cannot rotate")

	_, err = f.pool.Exec(ctx, `UPDATE domains SET status = 'verified' WHERE id = $1`, created.ID)
	require.NoError(t, err)
	_, err = f.svc.RotateDKIMKey(ctx, acme, created.ID)
	require.ErrorIs(t, err, domain.ErrDKIMRotationNotAllowed, "a domain onboarded this week is inside the cool-down")

	_, err = f.pool.Exec(ctx, `UPDATE domains SET dkim_rotated_at = now() - interval '8 days' WHERE id = $1`, created.ID)
	require.NoError(t, err)
	requested, err := f.svc.RotateDKIMKey(ctx, acme, created.ID)
	require.NoError(t, err)
	assert.True(t, requested.DkimRotationRequestedAt.Valid)
	_, err = f.svc.RotateDKIMKey(ctx, acme, created.ID)
	require.ErrorIs(t, err, domain.ErrDKIMRotationNotAllowed, "a rotation is already in progress")

	published, err := f.q.MarkDomainDKIMRotationPublished(ctx, db.MarkDomainDKIMRotationPublishedParams{ID: created.ID, RequestedAt: requested.DkimRotationRequestedAt})
	require.NoError(t, err)
	require.EqualValues(t, 1, published)
	marked, err := f.q.GetDomain(ctx, created.ID)
	require.NoError(t, err)
	oldActive, newActive := "s1", "s2"
	rotated, err := f.q.CompleteDomainDKIMRotation(ctx, db.CompleteDomainDKIMRotationParams{
		ID: created.ID, NewActiveSelector: &newActive, OldActiveSelector: &oldActive, OldActiveVerified: true,
		PublishedAt: marked.DkimRotationPublishedAt,
	})
	require.NoError(t, err)
	assert.Equal(t, "s2", *rotated.DkimActiveSelector)
	assert.False(t, rotated.DkimRotationRequestedAt.Valid)
	assert.True(t, rotated.DkimStagingVerified, "the old key stays published and verified as the standby")
	var purposes []string
	for _, instruction := range f.svc.Instructions(rotated) {
		purposes = append(purposes, instruction.Purpose+" "+instruction.Name)
	}
	assert.Contains(t, purposes, "dkim_active s2._domainkey.rotate.example.com")
	assert.Contains(t, purposes, "dkim_staging s1._domainkey.rotate.example.com")

	_, err = f.svc.RotateDKIMKey(ctx, acme, created.ID)
	require.ErrorIs(t, err, domain.ErrDKIMRotationNotAllowed, "the old key must outlive mail signed with it")
}

func TestIntegrationScheduledDKIMRotationsAreDueByAge(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme := f.workspace(t, "acme")
	old, _, err := f.svc.Create(ctx, acme, "old.example.com", "")
	require.NoError(t, err)
	fresh, _, err := f.svc.Create(ctx, acme, "fresh.example.com", "")
	require.NoError(t, err)
	pending, _, err := f.svc.Create(ctx, acme, "pending.example.com", "")
	require.NoError(t, err)
	_, err = f.pool.Exec(ctx, `UPDATE domains SET status = 'verified' WHERE id = ANY($1)`, []uuid.UUID{old.ID, fresh.ID})
	require.NoError(t, err)
	_, err = f.pool.Exec(ctx, `UPDATE domains SET dkim_rotated_at = now() - interval '200 days' WHERE id = ANY($1)`, []uuid.UUID{old.ID, pending.ID})
	require.NoError(t, err)

	requested, err := f.q.RequestDueDKIMRotations(ctx, time.Now().Add(-180*24*time.Hour))
	require.NoError(t, err)
	assert.EqualValues(t, 1, requested, "only the verified domain whose key is older than the interval")
	awaiting, err := f.q.ListDomainsAwaitingDKIMRotationKey(ctx)
	require.NoError(t, err)
	require.Len(t, awaiting, 1)
	assert.Equal(t, old.ID, awaiting[0].ID)

	_, err = f.pool.Exec(ctx, `UPDATE domains SET sending_enabled = FALSE WHERE id = $1`, old.ID)
	require.NoError(t, err)
	awaiting, err = f.q.ListDomainsAwaitingDKIMRotationKey(ctx)
	require.NoError(t, err)
	assert.Empty(t, awaiting, "a domain whose sending was disabled gets no new key")
}

func TestIntegrationDKIMRotationCompletesWithTheDefaultSelector(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	created, _, err := f.svc.Create(ctx, f.workspace(t, "acme"), "legacy.example.com", "")
	require.NoError(t, err)
	_, err = f.pool.Exec(ctx, `UPDATE domains SET dkim_active_selector = NULL, dkim_rotation_requested_at = now(), dkim_rotation_published_at = now() WHERE id = $1`, created.ID)
	require.NoError(t, err)
	marked, err := f.q.GetDomain(ctx, created.ID)
	require.NoError(t, err)

	newActive := "s2"
	rotated, err := f.q.CompleteDomainDKIMRotation(ctx, db.CompleteDomainDKIMRotationParams{
		ID: created.ID, NewActiveSelector: &newActive, OldActiveSelector: nil, PublishedAt: marked.DkimRotationPublishedAt,
	})

	require.NoError(t, err, "an unset selector signs as s1, so the rotation completes")
	assert.Equal(t, "s2", *rotated.DkimActiveSelector)
}

// TestIntegrationSendingSwitchesOffAndOnAgain is what a declarative client relies on: switching
// sending off undoes only what switching it on did, and switching it on again restores it.
func TestIntegrationSendingSwitchesOffAndOnAgain(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme := f.workspace(t, "acme")
	created, _, err := f.svc.Create(ctx, acme, "mail.example.com", "reports@mail.example.com")
	require.NoError(t, err)
	mta, err := f.q.CreateListener(ctx, db.CreateListenerParams{TenantID: acme.ID, DisplayName: "Inbound", ListenerType: "mta", StreamType: "system"})
	require.NoError(t, err)
	_, err = f.q.CreateInboundRoute(ctx, db.CreateInboundRouteParams{TenantID: acme.ID, MtaListenerID: mta.ID, InboundVerificationToken: "vroute", DomainName: "mail.example.com"})
	require.NoError(t, err)
	submission, err := f.q.CreateListener(ctx, db.CreateListenerParams{TenantID: acme.ID, DisplayName: "Outbound", ListenerType: "submission", StreamType: "transactional"})
	require.NoError(t, err)
	_, err = f.svc.ReplacePolicy(ctx, acme, submission.ID, []domain.Grant{{DomainID: created.ID}})
	require.NoError(t, err)

	_, err = f.svc.Replace(ctx, acme, created.ID, domain.ReplaceInput{ReportAddress: new("reports@mail.example.com")})
	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid, "a domain that does not send has no DMARC report address")
	_, err = f.svc.Replace(ctx, acme, created.ID, domain.ReplaceInput{ReportAddress: new("")})
	require.ErrorAs(t, err, &invalid, "an empty report address is not null")

	off, err := f.svc.Replace(ctx, acme, created.ID, domain.ReplaceInput{})
	require.NoError(t, err)
	assert.False(t, off.SendingEnabled)
	assert.Nil(t, off.DmarcReportAddress)
	assert.Empty(t, f.svc.Instructions(off))
	assert.Equal(t, 1, f.jobs(t, "domain_dns_deprovision"))
	var sendingDisabled bool
	require.NoError(t, f.pool.QueryRow(ctx, `SELECT (payload->>'sending_disabled')::boolean FROM workflow_jobs WHERE job_type = 'domain_dns_deprovision'`).Scan(&sendingDisabled))
	assert.True(t, sendingDisabled)
	var routes int
	require.NoError(t, f.pool.QueryRow(ctx, `SELECT count(*) FROM inbound_routes WHERE domain_name = 'mail.example.com'`).Scan(&routes))
	assert.Equal(t, 1, routes, "the inbound route stays")
	grants, err := f.svc.Policy(ctx, acme, submission.ID)
	require.NoError(t, err)
	require.Len(t, grants, 1, "the grant stays, inactive while the domain does not send")
	_, err = f.svc.ReplacePolicy(ctx, acme, submission.ID, []domain.Grant{{DomainID: created.ID}})
	require.NoError(t, err, "a policy naming the domain can still be applied")

	again, err := f.svc.Replace(ctx, acme, created.ID, domain.ReplaceInput{})
	require.NoError(t, err)
	assert.False(t, again.SendingEnabled)
	assert.Equal(t, 1, f.jobs(t, "domain_dns_deprovision"), "switching off what is off queues nothing")

	_, err = f.svc.Replace(ctx, acme, created.ID, domain.ReplaceInput{SendingEnabled: true})
	require.ErrorIs(t, err, domain.ErrSendingCleanupPending)
	_, _, err = f.svc.Create(ctx, acme, "mail.example.com", "")
	require.ErrorIs(t, err, domain.ErrSendingCleanupPending, "createDomain waits for the removal too")
	_, err = f.pool.Exec(ctx, `UPDATE workflow_jobs SET status = 'succeeded' WHERE job_type = 'domain_dns_deprovision'`)
	require.NoError(t, err)

	on, err := f.svc.Replace(ctx, acme, created.ID, domain.ReplaceInput{SendingEnabled: true, ReportAddress: new("dmarc@mail.example.com")})
	require.NoError(t, err)
	assert.True(t, on.SendingEnabled)
	assert.Equal(t, "dmarc@mail.example.com", *on.DmarcReportAddress)
	assert.Equal(t, []string{created.VerificationToken, created.VerificationToken}, f.dns.published, "the records are published again")
	grants, err = f.svc.Policy(ctx, acme, submission.ID)
	require.NoError(t, err)
	assert.Len(t, grants, 1)

	same, err := f.svc.Replace(ctx, acme, created.ID, domain.ReplaceInput{SendingEnabled: true})
	require.NoError(t, err)
	assert.True(t, same.SendingEnabled)
	assert.Nil(t, same.DmarcReportAddress, "with sending unchanged only the report address is replaced")
	assert.Len(t, f.dns.published, 2, "switching on what is on publishes nothing")
}

// TestIntegrationSwitchingOffWaitsForAPublication checks that switching sending off waits while a
// publication holds the domain, so the removal it queues cannot run before the publication's writes.
func TestIntegrationSwitchingOffWaitsForAPublication(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme := f.workspace(t, "acme")
	created, _, err := f.svc.Create(ctx, acme, "mail.example.com", "")
	require.NoError(t, err)

	publication, err := f.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = publication.Rollback(ctx) }()
	_, err = db.New(publication).GetDomainForPublish(ctx, created.ID)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := f.svc.Replace(ctx, acme, created.ID, domain.ReplaceInput{})
		done <- err
	}()
	require.Eventually(t, func() bool {
		var waiting int
		err := f.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%FOR UPDATE%'`).Scan(&waiting)
		return err == nil && waiting == 1
	}, 10*time.Second, 10*time.Millisecond, "switching off waits for the publication")
	assert.Zero(t, f.jobs(t, "domain_dns_deprovision"), "nothing is queued while the publication runs")

	require.NoError(t, publication.Commit(ctx))
	require.NoError(t, <-done)
	assert.Equal(t, 1, f.jobs(t, "domain_dns_deprovision"))
}

// TestIntegrationAStaleVerificationIsDropped checks that a DNS verification result read before
// sending was switched off cannot restore the verification that switching off cleared.
func TestIntegrationAStaleVerificationIsDropped(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme := f.workspace(t, "acme")
	created, _, err := f.svc.Create(ctx, acme, "mail.example.com", "")
	require.NoError(t, err)
	verified := db.UpdateDomainVerificationParams{
		ID: created.ID, SpfVerified: new(true), DkimActiveVerified: true, DkimVerified: new(true), DmarcVerified: new(true),
		Status: new("verified"), CheckedReportAddress: created.DmarcReportAddress, CheckedAt: created.DnsLastCheckedAt,
	}

	_, err = f.svc.Replace(ctx, acme, created.ID, domain.ReplaceInput{})
	require.NoError(t, err)
	_, err = f.q.UpdateDomainVerification(ctx, verified)
	require.ErrorIs(t, err, pgx.ErrNoRows, "a domain that no longer sends keeps its cleared state")

	_, err = f.pool.Exec(ctx, `UPDATE workflow_jobs SET status = 'succeeded' WHERE job_type = 'domain_dns_deprovision'`)
	require.NoError(t, err)
	on, err := f.svc.Replace(ctx, acme, created.ID, domain.ReplaceInput{SendingEnabled: true})
	require.NoError(t, err)
	checked, err := f.q.UpdateDomainVerification(ctx, db.UpdateDomainVerificationParams{
		ID: on.ID, SpfVerified: new(false), DkimVerified: new(false), DmarcVerified: new(false),
		Status: new("pending"), CheckedReportAddress: on.DmarcReportAddress, CheckedAt: on.DnsLastCheckedAt,
	})
	require.NoError(t, err, "a result for the state it was checked against is recorded")
	_, err = f.q.UpdateDomainVerification(ctx, verified)
	require.ErrorIs(t, err, pgx.ErrNoRows, "a result read before a later check is dropped")
	assert.True(t, checked.DnsLastCheckedAt.Valid)
}

func TestIntegrationAnInboundOnlyDomainStaysInboundOnly(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	acme, other := f.workspace(t, "acme"), f.workspace(t, "other")
	inbound, err := f.q.CreateInboundOnlyDomain(ctx, db.CreateInboundOnlyDomainParams{TenantID: acme.ID, DomainName: "in.example.com", VerificationToken: "vinbound"})
	require.NoError(t, err)

	same, err := f.svc.Replace(ctx, acme, inbound.ID, domain.ReplaceInput{})
	require.NoError(t, err)
	assert.False(t, same.SendingEnabled)
	assert.Zero(t, f.jobs(t, "domain_dns_deprovision"))
	_, err = f.svc.Replace(ctx, other, inbound.ID, domain.ReplaceInput{SendingEnabled: true})
	require.ErrorIs(t, err, domain.ErrNotFound, "another workspace's domain is not found")
}
