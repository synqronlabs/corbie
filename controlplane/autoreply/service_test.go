// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package autoreply

import (
	"context"
	"errors"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// apiPage is a page of two rows positioned at cursor, forwards or backwards.
func apiPage(t *testing.T, cursor []string, reverse bool) api.Page {
	t.Helper()
	return api.Page{Size: 2, Cursor: cursor, Reverse: reverse}
}

// fakeStore answers the queries a test exercises and records what it was asked.
type fakeStore struct {
	row        db.AutoReplyTemplate
	rowErr     error
	byRef      db.AutoReplyTemplate
	byRefErr   error
	rows       []db.AutoReplyTemplate
	domains    []db.ListDomainSendingReadinessByTenantRow
	domainsErr error
	domain     db.Domain
	domainErr  error
	domainName string
	updateErr  error
	activeErr  error
	deleteErr  error
	created    *db.CreateAutoReplyTemplateParams
	forward    db.ListAutoReplyTemplatesByTenantParams
	reverse    db.ListAutoReplyTemplatesByTenantReverseParams
	activated  *bool
}

func (f *fakeStore) LockTenantForAutoReplyTemplateCreate(context.Context, uuid.UUID) (uuid.UUID, error) {
	return uuid.Nil(), nil
}

func (f *fakeStore) CreateAutoReplyTemplate(_ context.Context, arg db.CreateAutoReplyTemplateParams) (db.AutoReplyTemplate, error) {
	f.created = &arg
	return f.row, nil
}

func (f *fakeStore) GetAutoReplyTemplateByRef(context.Context, db.GetAutoReplyTemplateByRefParams) (db.AutoReplyTemplate, error) {
	return f.byRef, f.byRefErr
}

func (f *fakeStore) GetAutoReplyTemplateByTenant(context.Context, db.GetAutoReplyTemplateByTenantParams) (db.AutoReplyTemplate, error) {
	return f.row, f.rowErr
}

func (f *fakeStore) UpdateAutoReplyTemplateByTenant(context.Context, db.UpdateAutoReplyTemplateByTenantParams) (db.AutoReplyTemplate, error) {
	return f.row, f.updateErr
}

func (f *fakeStore) SetAutoReplyTemplateActiveByTenant(_ context.Context, arg db.SetAutoReplyTemplateActiveByTenantParams) (db.AutoReplyTemplate, error) {
	f.activated = arg.IsActive
	return f.row, f.activeErr
}

func (f *fakeStore) DeleteAutoReplyTemplateByTenant(context.Context, db.DeleteAutoReplyTemplateByTenantParams) (db.AutoReplyTemplate, error) {
	return f.row, f.deleteErr
}

func (f *fakeStore) ListAutoReplyTemplatesByTenant(_ context.Context, arg db.ListAutoReplyTemplatesByTenantParams) ([]db.AutoReplyTemplate, error) {
	f.forward = arg
	return f.rows, nil
}

func (f *fakeStore) ListAutoReplyTemplatesByTenantReverse(_ context.Context, arg db.ListAutoReplyTemplatesByTenantReverseParams) ([]db.AutoReplyTemplate, error) {
	f.reverse = arg
	return f.rows, nil
}

func (f *fakeStore) ListDomainSendingReadinessByTenant(context.Context, uuid.UUID) ([]db.ListDomainSendingReadinessByTenantRow, error) {
	return f.domains, f.domainsErr
}

func (f *fakeStore) GetDomainByName(_ context.Context, arg db.GetDomainByNameParams) (db.Domain, error) {
	f.domainName = arg.DomainName
	return f.domain, f.domainErr
}

func (f *fakeStore) GetEffectiveTenantQuotas(context.Context, uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	return db.GetEffectiveTenantQuotasRow{MaxAutoReplyTemplates: -1}, nil
}

func (f *fakeStore) GetTenantQuotaUsage(context.Context, uuid.UUID) (db.GetTenantQuotaUsageRow, error) {
	return db.GetTenantQuotaUsageRow{}, nil
}

// noTx is a transaction runner for read-only tests; a write that uses it fails the test.
type noTx struct{}

func (noTx) RunInTx(context.Context, func(db.Querier) error) error {
	return errors.New("autoreply: unexpected transaction")
}

func newTestService(t *testing.T, store Store) *Service {
	t.Helper()
	svc, err := NewService(store, noTx{})
	require.NoError(t, err)
	return svc
}

func TestGetHidesMissingRowAsNotFound(t *testing.T) {
	svc := newTestService(t, &fakeStore{rowErr: pgx.ErrNoRows})

	_, err := svc.Get(context.Background(), tenant.Tenant{ID: uuid.New()}, uuid.New())

	assert.ErrorIs(t, err, ErrNotFound)
}

func TestGetByRefHidesMissingRowAsNotFound(t *testing.T) {
	svc := newTestService(t, &fakeStore{byRefErr: pgx.ErrNoRows})

	_, err := svc.GetByRef(context.Background(), tenant.Tenant{ID: uuid.New()}, "missing")

	assert.ErrorIs(t, err, ErrNotFound)
}

func TestCreateValidatesReferenceBeforeWriting(t *testing.T) {
	store := &fakeStore{}
	svc := newTestService(t, store)
	textBody := "Thanks"

	_, err := svc.Create(context.Background(), tenant.Tenant{ID: uuid.New()}, CreateInput{
		TemplateRef: "not a reference",
		Content: Content{
			DisplayName: "Support", FromAddress: "support@example.com", Subject: "Re: hi", TextBody: &textBody,
		},
	})

	require.Error(t, err)
	assert.Nil(t, store.created, "an invalid reference never reaches the store")
}

func TestListReadsThePreviousPageBackwards(t *testing.T) {
	id := uuid.New()
	store := &fakeStore{rows: []db.AutoReplyTemplate{{ID: id, TemplateRef: "vacation"}}}
	svc := newTestService(t, store)
	page := apiPage(t, []string{"vacation", id.String()}, true)

	_, err := svc.List(context.Background(), tenant.Tenant{ID: uuid.New()}, page)

	require.NoError(t, err)
	assert.Equal(t, "vacation", store.reverse.BeforeTemplateRef)
	assert.Equal(t, id, store.reverse.BeforeID)
	assert.True(t, store.reverse.HasCursor)
	assert.Equal(t, int32(3), store.reverse.Limit)
}

func TestSetActiveRefusesUnreadySender(t *testing.T) {
	id, tenantID := uuid.New(), uuid.New()
	store := &fakeStore{
		row:       db.AutoReplyTemplate{ID: id, TenantID: tenantID, FromAddress: "support@example.com"},
		domainErr: pgx.ErrNoRows,
	}
	svc := newTestService(t, store)

	_, err := svc.SetActive(context.Background(), tenant.Tenant{ID: tenantID}, id, true)

	require.ErrorIs(t, err, ErrSenderDomainNotFound)
	assert.Nil(t, store.activated, "an unready sender is never activated")
}

// quotaStub answers the two queries the quota check reads.
type quotaStub struct {
	limit int32
	usage int64
}

func (q quotaStub) GetEffectiveTenantQuotas(context.Context, uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	return db.GetEffectiveTenantQuotasRow{MaxAutoReplyTemplates: q.limit}, nil
}

func (q quotaStub) GetTenantQuotaUsage(context.Context, uuid.UUID) (db.GetTenantQuotaUsageRow, error) {
	return db.GetTenantQuotaUsageRow{AutoReplyTemplates: q.usage}, nil
}

func (quotaStub) CountListenerCredentialsByListener(context.Context, uuid.UUID) (int64, error) {
	return 0, nil
}

func (quotaStub) CountWebhookSubscriptionsByListener(context.Context, uuid.UUID) (int64, error) {
	return 0, nil
}

func (quotaStub) CountRecipientSetMembers(context.Context, uuid.UUID) (int64, error) {
	return 0, nil
}

func (quotaStub) CountIPAddressesByPool(context.Context, *uuid.UUID) (int64, error) {
	return 0, nil
}

func (quotaStub) ListDedicatedIPLeasesByPool(context.Context, uuid.UUID) ([]db.DedicatedIpLease, error) {
	return nil, nil
}

func TestRequireQuotaRefusesCreationPastTheLimit(t *testing.T) {
	err := requireQuota(context.Background(), quotaStub{limit: 2, usage: 2}, uuid.New())

	assert.ErrorIs(t, err, ErrQuotaExceeded)
}

func TestRequireQuotaAllowsCreationUnderTheLimit(t *testing.T) {
	for _, quota := range []quotaStub{{limit: -1, usage: 1000}, {limit: 3, usage: 2}} {
		require.NoError(t, requireQuota(context.Background(), quota, uuid.New()))
	}
}
