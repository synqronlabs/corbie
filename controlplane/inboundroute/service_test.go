// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package inboundroute

import (
	"context"
	"errors"
	"strings"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/tenant"
	"corbie.sh/dns"
	db "corbie.sh/store/postgres/gen"
)

// fakeStore answers the operations a test exercises. An operation a test does not configure
// answers its zero value.
type fakeStore struct {
	lockErr error

	listener    db.Listener
	listenerErr error

	domain    db.Domain
	domainErr error

	createdDomain    *db.CreateInboundOnlyDomainParams
	createDomainErr  error
	createdRoute     *db.CreateInboundRouteParams
	createRouteErr   error
	route            db.InboundRoute
	routeErr         error
	updated          db.UpdateInboundRouteByTenantParams
	updateErr        error
	deleteErr        error
	listed           *db.ListInboundRoutesByTenantParams
	listedFiltered   *db.ListFilteredInboundRoutesByTenantParams
	listRows         []db.InboundRoute
	listErr          error
	limits           db.GetEffectiveTenantQuotasRow
	limitsErr        error
	usage            db.GetTenantQuotaUsageRow
	usageErr         error
	lockedForTenant  uuid.UUID
	createdDomains   int
	createdRoutes    int
	deletedForTenant uuid.UUID
}

func (f *fakeStore) LockTenantForInboundRouteCreate(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	f.lockedForTenant = id
	return id, f.lockErr
}

func (f *fakeStore) GetListenerByTenant(context.Context, db.GetListenerByTenantParams) (db.Listener, error) {
	return f.listener, f.listenerErr
}

func (f *fakeStore) GetDomainByName(context.Context, db.GetDomainByNameParams) (db.Domain, error) {
	return f.domain, f.domainErr
}

func (f *fakeStore) CreateInboundOnlyDomain(_ context.Context, arg db.CreateInboundOnlyDomainParams) (db.Domain, error) {
	f.createdDomain = &arg
	f.createdDomains++
	return db.Domain{}, f.createDomainErr
}

func (f *fakeStore) CreateInboundRoute(_ context.Context, arg db.CreateInboundRouteParams) (db.InboundRoute, error) {
	f.createdRoute = &arg
	f.createdRoutes++
	if f.createRouteErr != nil {
		return db.InboundRoute{}, f.createRouteErr
	}
	return f.route, nil
}

func (f *fakeStore) GetInboundRouteByTenant(context.Context, db.GetInboundRouteByTenantParams) (db.InboundRoute, error) {
	return f.route, f.routeErr
}

func (f *fakeStore) ListInboundRoutesByTenant(_ context.Context, arg db.ListInboundRoutesByTenantParams) ([]db.InboundRoute, error) {
	f.listed = &arg
	return f.listRows, f.listErr
}

func (f *fakeStore) ListFilteredInboundRoutesByTenant(_ context.Context, arg db.ListFilteredInboundRoutesByTenantParams) ([]db.InboundRoute, error) {
	f.listedFiltered = &arg
	return f.listRows, f.listErr
}

func (f *fakeStore) UpdateInboundRouteByTenant(_ context.Context, arg db.UpdateInboundRouteByTenantParams) (db.InboundRoute, error) {
	f.updated = arg
	if f.updateErr != nil {
		return db.InboundRoute{}, f.updateErr
	}
	return f.route, nil
}

func (f *fakeStore) DeleteInboundRouteByTenant(_ context.Context, arg db.DeleteInboundRouteByTenantParams) (db.InboundRoute, error) {
	f.deletedForTenant = arg.TenantID
	return db.InboundRoute{}, f.deleteErr
}

func (f *fakeStore) GetEffectiveTenantQuotas(context.Context, uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	return f.limits, f.limitsErr
}

func (f *fakeStore) CountListenerCredentialsByListener(context.Context, uuid.UUID) (int64, error) {
	return 0, nil
}

func (f *fakeStore) CountWebhookSubscriptionsByListener(context.Context, uuid.UUID) (int64, error) {
	return 0, nil
}

func (f *fakeStore) CountRecipientSetMembers(context.Context, uuid.UUID) (int64, error) {
	return 0, nil
}

func (f *fakeStore) CountIPAddressesByPool(context.Context, *uuid.UUID) (int64, error) {
	return 0, nil
}

func (f *fakeStore) ListDedicatedIPLeasesByPool(context.Context, uuid.UUID) ([]db.DedicatedIpLease, error) {
	return nil, nil
}

func (f *fakeStore) GetTenantQuotaUsage(context.Context, uuid.UUID) (db.GetTenantQuotaUsageRow, error) {
	return f.usage, f.usageErr
}

// errTx is the TxRunner for tests that never create through the Service: reaching it means a test
// used an operation that needs a database transaction the fake store cannot provide.
type errTx struct{}

var errNoTx = errors.New("test: this test needs a database transaction")

func (errTx) RunInTx(context.Context, func(db.Querier) error) error { return errNoTx }

func newTestService(t *testing.T, store Store) *Service {
	t.Helper()
	svc, err := NewService(Options{
		Store: store, Tx: errTx{}, DNSConfig: dns.DomainDNSConfig{InboundSMTPHostname: "mx.corbie.test"},
	})
	require.NoError(t, err)
	return svc
}

// unlimitedQuotas is the default profile's limits, which bound nothing.
func unlimitedQuotas() db.GetEffectiveTenantQuotasRow {
	return db.GetEffectiveTenantQuotasRow{MaxDomains: -1, MaxInboundRoutes: -1}
}

func mtaListener() db.Listener {
	return db.Listener{ListenerType: "mta"}
}

func workspace() tenant.Tenant {
	return tenant.Tenant{ID: uuid.New()}
}

func TestNormalizeDomainName(t *testing.T) {
	got, err := normalizeDomainName("  Inbound.Example.COM. ")
	require.NoError(t, err)
	assert.Equal(t, "inbound.example.com", got, "a route's name is stored as the domain resource stores it")

	for name, value := range map[string]string{
		"blank":           " ",
		"localhost":       "localhost",
		"wildcard":        "*.example.com",
		"too long":        strings.Repeat("a.", 127) + "com",
		"IP address":      "192.0.2.1",
		"one label":       "example",
		"empty label":     "a..example.com",
		"long label":      strings.Repeat("a", 64) + ".com",
		"leading hyphen":  "-a.example.com",
		"invalid rune":    "ex_ample.com",
		"non-ASCII label": "exämple.com",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := normalizeDomainName(value)
			require.Error(t, err)
		})
	}
}

func TestVerificationTokenNamesTheSchedulerChallenge(t *testing.T) {
	token, err := verificationToken()
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(token, "inb-v"), "the scheduler matches corbie-inbound=<token>: %s", token)
	assert.LessOrEqual(t, len(token), 100, "the token fits inbound_routes.inbound_verification_token")

	other, err := verificationToken()
	require.NoError(t, err)
	assert.NotEqual(t, token, other)
}

func TestCreateRejectsAnInvalidDomainBeforeTouchingTheStore(t *testing.T) {
	svc := newTestService(t, &fakeStore{})
	_, err := svc.Create(context.Background(), workspace(), CreateInput{ListenerID: uuid.New(), DomainName: "localhost"})
	require.Error(t, err)
}

func TestCreateRequiresAnOwnedDomainUnlessOnboarding(t *testing.T) {
	store := &fakeStore{listener: mtaListener(), domainErr: pgx.ErrNoRows}
	_, err := create(context.Background(), store, uuid.New(), CreateInput{ListenerID: uuid.New(), DomainName: "inbound.example.test"}, "inbound.example.test")
	require.ErrorIs(t, err, ErrDomainNotFound)
	assert.Zero(t, store.createdDomains)
	assert.Zero(t, store.createdRoutes)
}

func TestCreateOnboardsAnInboundOnlyDomainWhenAllowed(t *testing.T) {
	store := &fakeStore{listener: mtaListener(), domainErr: pgx.ErrNoRows, limits: unlimitedQuotas()}
	tenantID, listenerID := uuid.New(), uuid.New()
	in := CreateInput{ListenerID: listenerID, DomainName: "inbound.example.test", OnboardDomainIfMissing: true}

	_, err := create(context.Background(), store, tenantID, in, "inbound.example.test")
	require.NoError(t, err)
	require.NotNil(t, store.createdDomain)
	assert.Equal(t, tenantID, store.createdDomain.TenantID)
	assert.Equal(t, "inbound.example.test", store.createdDomain.DomainName)
	assert.Contains(t, store.createdDomain.VerificationToken, "inb-")
	require.NotNil(t, store.createdRoute)
	assert.Equal(t, tenantID, store.createdRoute.TenantID)
	assert.Equal(t, listenerID, store.createdRoute.MtaListenerID)
	assert.Equal(t, tenantID, store.lockedForTenant, "the workspace is locked for the whole create")
}

func TestCreateRejectsANonMTAOrMissingListener(t *testing.T) {
	tests := map[string]struct {
		listener db.Listener
		err      error
		want     error
	}{
		"missing":    {err: pgx.ErrNoRows, want: ErrListenerNotFound},
		"submission": {listener: db.Listener{ListenerType: "submission"}, want: ErrNotMTAListener},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			store := &fakeStore{listener: test.listener, listenerErr: test.err}
			_, err := create(context.Background(), store, uuid.New(), CreateInput{ListenerID: uuid.New()}, "inbound.example.test")
			require.ErrorIs(t, err, test.want)
		})
	}
}

func TestCreateEnforcesInboundRouteQuota(t *testing.T) {
	store := &fakeStore{
		listener: mtaListener(),
		limits:   db.GetEffectiveTenantQuotasRow{MaxDomains: -1, MaxInboundRoutes: 2},
		usage:    db.GetTenantQuotaUsageRow{InboundRoutes: 2},
	}
	_, err := create(context.Background(), store, uuid.New(), CreateInput{ListenerID: uuid.New()}, "inbound.example.test")
	require.ErrorIs(t, err, ErrQuotaExceeded)
	assert.Zero(t, store.createdRoutes, "a route over the limit is not inserted")
}

func TestCreateEnforcesDomainQuotaWhenOnboarding(t *testing.T) {
	store := &fakeStore{
		listener: mtaListener(), domainErr: pgx.ErrNoRows,
		limits: db.GetEffectiveTenantQuotasRow{MaxDomains: 1, MaxInboundRoutes: -1}, usage: db.GetTenantQuotaUsageRow{Domains: 1},
	}
	in := CreateInput{ListenerID: uuid.New(), OnboardDomainIfMissing: true}
	_, err := create(context.Background(), store, uuid.New(), in, "inbound.example.test")
	require.ErrorIs(t, err, ErrDomainQuotaExceeded)
	assert.Zero(t, store.createdDomains, "a domain over the limit is not inserted")
}

func TestCreateAllowsUnlimitedQuota(t *testing.T) {
	store := &fakeStore{
		listener: mtaListener(),
		limits:   db.GetEffectiveTenantQuotasRow{MaxInboundRoutes: -1, MaxDomains: -1},
		usage:    db.GetTenantQuotaUsageRow{InboundRoutes: 1_000},
	}
	_, err := create(context.Background(), store, uuid.New(), CreateInput{ListenerID: uuid.New()}, "inbound.example.test")
	require.NoError(t, err)
	assert.Equal(t, 1, store.createdRoutes)
}

func TestCreateMapsConstraintViolations(t *testing.T) {
	tests := map[string]struct {
		store *fakeStore
		want  error
	}{
		"domain has a route": {
			store: &fakeStore{
				listener: mtaListener(), limits: unlimitedQuotas(),
				createRouteErr: &pgconn.PgError{Code: "23505", ConstraintName: constraintRouteDomainUnique},
			},
			want: ErrAlreadyExists,
		},
		"domain claimed elsewhere": {
			store: &fakeStore{
				listener: mtaListener(), domainErr: pgx.ErrNoRows, limits: unlimitedQuotas(),
				createDomainErr: &pgconn.PgError{Code: "23505", ConstraintName: constraintDomainGloballyUnique},
			},
			want: ErrDomainAlreadyClaimed,
		},
		"workspace closed": {
			store: &fakeStore{listener: mtaListener(), domainErr: pgx.ErrNoRows, createDomainErr: pgx.ErrNoRows, limits: unlimitedQuotas()},
			want:  tenant.ErrClosed,
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			in := CreateInput{ListenerID: uuid.New(), OnboardDomainIfMissing: true}
			_, err := create(context.Background(), test.store, uuid.New(), in, "inbound.example.test")
			require.ErrorIs(t, err, test.want)
		})
	}
}

func TestCreateMapsAMissingWorkspace(t *testing.T) {
	store := &fakeStore{listener: mtaListener(), lockErr: pgx.ErrNoRows}
	_, err := create(context.Background(), store, uuid.New(), CreateInput{ListenerID: uuid.New()}, "inbound.example.test")
	require.ErrorIs(t, err, tenant.ErrNotFound)
}

func TestGetMapsNoRowsToNotFound(t *testing.T) {
	svc := newTestService(t, &fakeStore{routeErr: pgx.ErrNoRows})
	_, err := svc.Get(context.Background(), workspace(), uuid.New())
	require.ErrorIs(t, err, ErrNotFound)
}

func TestDeleteMapsNoRowsToNotFound(t *testing.T) {
	svc := newTestService(t, &fakeStore{deleteErr: pgx.ErrNoRows})
	err := svc.Delete(context.Background(), workspace(), uuid.New())
	require.ErrorIs(t, err, ErrNotFound)
}

func TestDeleteFiltersByTheResolvedWorkspace(t *testing.T) {
	store := &fakeStore{}
	workspace := workspace()
	require.NoError(t, newTestService(t, store).Delete(context.Background(), workspace, uuid.New()))
	assert.Equal(t, workspace.ID, store.deletedForTenant)
}

func TestUpdateRequiresTheWorkspaceToOwnTheDomain(t *testing.T) {
	store := &fakeStore{listener: mtaListener(), domainErr: pgx.ErrNoRows}
	_, err := newTestService(t, store).Update(context.Background(), workspace(), uuid.New(), UpdateInput{
		ListenerID: uuid.New(), DomainName: "inbound.example.test",
	})
	require.ErrorIs(t, err, ErrDomainNotFound)
}

func TestUpdateRotatesTheChallengeForTheResolvedWorkspace(t *testing.T) {
	store := &fakeStore{listener: mtaListener()}
	workspace, routeID := workspace(), uuid.New()
	_, err := newTestService(t, store).Update(context.Background(), workspace, routeID, UpdateInput{
		ListenerID: uuid.New(), DomainName: " Inbound.Example.Test. ",
	})
	require.NoError(t, err)
	assert.Equal(t, workspace.ID, store.updated.TenantID)
	assert.Equal(t, routeID, store.updated.ID)
	assert.Equal(t, "inbound.example.test", store.updated.DomainName)
	assert.Contains(t, store.updated.InboundVerificationToken, "inb-")
}
