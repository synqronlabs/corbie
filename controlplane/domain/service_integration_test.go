//go:build integration

package domain_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/google/uuid"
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
	assert.NotEqual(t, uuid.Nil, created.ID)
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
	_, err = f.q.GetInboundRouteByDomain(ctx, "mail.example.com")
	require.Error(t, err, "the domain's inbound route goes with it")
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

	grants, err := f.svc.ReplacePolicy(ctx, acme, submission.ID, []domain.Grant{{DomainID: mine.ID, SubdomainScope: "include_subdomains"}})
	require.NoError(t, err)
	require.Len(t, grants, 1)
	assert.Equal(t, "include_subdomains", grants[0].SubdomainScope)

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
