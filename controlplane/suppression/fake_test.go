// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package suppression

import (
	"context"
	"log/slog"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

// fakeStore answers the operations a test exercises and records what the service asked it. Methods
// a test does not use still answer, so a test names only the state it needs.
type fakeStore struct {
	tenantErr          error
	tenantRow          db.TenantSuppressionList
	getTenantParams    []db.GetTenantSuppressionParams
	createTenantParams *db.CreateManualTenantSuppressionParams
	createTenantRow    db.TenantSuppressionList
	createTenantErr    error
	updateTenantParams *db.UpdateTenantSuppressionParams
	updateTenantRow    db.TenantSuppressionList
	updateTenantErr    error
	deleteTenantParams *db.DeleteTenantSuppressionParams
	deleteTenantErr    error

	listQuery      string
	listTenantArgs any
	listTenantRows []db.TenantSuppressionList
	listTenantErr  error

	globalErr          error
	globalRow          db.GlobalSuppressionList
	createGlobalParams *db.CreateGlobalSuppressionParams
	createGlobalRow    db.GlobalSuppressionList
	createGlobalErr    error
	updateGlobalParams *db.UpdateGlobalSuppressionParams
	updateGlobalRow    db.GlobalSuppressionList
	updateGlobalErr    error
	deleteGlobalArg    string
	deleteGlobalErr    error
	listGlobalArgs     db.ListGlobalSuppressionsParams
	listGlobalRows     []db.GlobalSuppressionList
	listGlobalErr      error

	quotas    db.GetEffectiveTenantQuotasRow
	quotasErr error
	usage     db.GetTenantQuotaUsageRow
	usageErr  error

	tenantCalls int
	globalCalls int
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		tenantErr: pgx.ErrNoRows,
		globalErr: pgx.ErrNoRows,
		quotas:    db.GetEffectiveTenantQuotasRow{MaxManualTenantSuppressions: -1},
	}
}

func (f *fakeStore) GetTenantSuppression(_ context.Context, arg db.GetTenantSuppressionParams) (db.TenantSuppressionList, error) {
	f.tenantCalls++
	f.getTenantParams = append(f.getTenantParams, arg)
	return f.tenantRow, f.tenantErr
}

func (f *fakeStore) CreateManualTenantSuppression(_ context.Context, arg db.CreateManualTenantSuppressionParams) (db.TenantSuppressionList, error) {
	f.tenantCalls++
	f.createTenantParams = &arg
	return f.createTenantRow, f.createTenantErr
}

func (f *fakeStore) UpdateTenantSuppression(_ context.Context, arg db.UpdateTenantSuppressionParams) (db.TenantSuppressionList, error) {
	f.tenantCalls++
	f.updateTenantParams = &arg
	return f.updateTenantRow, f.updateTenantErr
}

func (f *fakeStore) DeleteTenantSuppression(_ context.Context, arg db.DeleteTenantSuppressionParams) (db.TenantSuppressionList, error) {
	f.tenantCalls++
	f.deleteTenantParams = &arg
	return db.TenantSuppressionList{}, f.deleteTenantErr
}

func (f *fakeStore) ListTenantSuppressions(_ context.Context, arg db.ListTenantSuppressionsParams) ([]db.TenantSuppressionList, error) {
	f.tenantCalls++
	f.listQuery, f.listTenantArgs = "forward", arg
	return f.listTenantRows, f.listTenantErr
}

func (f *fakeStore) ListTenantSuppressionsReverse(_ context.Context, arg db.ListTenantSuppressionsReverseParams) ([]db.TenantSuppressionList, error) {
	f.tenantCalls++
	f.listQuery, f.listTenantArgs = "reverse", arg
	return f.listTenantRows, f.listTenantErr
}

func (f *fakeStore) ListFilteredTenantSuppressions(_ context.Context, arg db.ListFilteredTenantSuppressionsParams) ([]db.TenantSuppressionList, error) {
	f.tenantCalls++
	f.listQuery, f.listTenantArgs = "filtered", arg
	return f.listTenantRows, f.listTenantErr
}

func (f *fakeStore) ListFilteredTenantSuppressionsReverse(_ context.Context, arg db.ListFilteredTenantSuppressionsReverseParams) ([]db.TenantSuppressionList, error) {
	f.tenantCalls++
	f.listQuery, f.listTenantArgs = "filtered-reverse", arg
	return f.listTenantRows, f.listTenantErr
}

func (f *fakeStore) CreateGlobalSuppression(_ context.Context, arg db.CreateGlobalSuppressionParams) (db.GlobalSuppressionList, error) {
	f.globalCalls++
	f.createGlobalParams = &arg
	return f.createGlobalRow, f.createGlobalErr
}

func (f *fakeStore) GetGlobalSuppression(context.Context, string) (db.GlobalSuppressionList, error) {
	f.globalCalls++
	return f.globalRow, f.globalErr
}

func (f *fakeStore) UpdateGlobalSuppression(_ context.Context, arg db.UpdateGlobalSuppressionParams) (db.GlobalSuppressionList, error) {
	f.globalCalls++
	f.updateGlobalParams = &arg
	return f.updateGlobalRow, f.updateGlobalErr
}

func (f *fakeStore) DeleteGlobalSuppression(_ context.Context, canonicalEmailAddress string) (db.GlobalSuppressionList, error) {
	f.globalCalls++
	f.deleteGlobalArg = canonicalEmailAddress
	return db.GlobalSuppressionList{}, f.deleteGlobalErr
}

func (f *fakeStore) ListGlobalSuppressions(_ context.Context, arg db.ListGlobalSuppressionsParams) ([]db.GlobalSuppressionList, error) {
	f.globalCalls++
	f.listGlobalArgs = arg
	return f.listGlobalRows, f.listGlobalErr
}

// fakeTx runs a resource's transaction against the fake store. The embedded Querier makes the fake
// satisfy db.Querier; only the methods createTenant calls are overridden, so any other call is a
// test failure rather than an accidental query.
type fakeTx struct {
	store *fakeStore
}

func (f fakeTx) RunInTx(ctx context.Context, fn func(db.Querier) error) error {
	return fn(fakeQuerier{store: f.store})
}

type fakeQuerier struct {
	db.Querier
	store *fakeStore
}

func (q fakeQuerier) LockTenantForSuppressionCreate(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return id, nil
}

func (q fakeQuerier) GetTenantSuppression(ctx context.Context, arg db.GetTenantSuppressionParams) (db.TenantSuppressionList, error) {
	return q.store.GetTenantSuppression(ctx, arg)
}

func (q fakeQuerier) CreateManualTenantSuppression(ctx context.Context, arg db.CreateManualTenantSuppressionParams) (db.TenantSuppressionList, error) {
	return q.store.CreateManualTenantSuppression(ctx, arg)
}

func (q fakeQuerier) GetEffectiveTenantQuotas(context.Context, uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	return q.store.quotas, q.store.quotasErr
}

func (q fakeQuerier) GetTenantQuotaUsage(context.Context, uuid.UUID) (db.GetTenantQuotaUsageRow, error) {
	return q.store.usage, q.store.usageErr
}

func newTestService(t *testing.T, store *fakeStore) *Service {
	t.Helper()
	svc, err := NewService(Options{Store: store, Tx: fakeTx{store: store}})
	require.NoError(t, err)
	return svc
}

func newTestHandler(t *testing.T, store *fakeStore) *Handler {
	t.Helper()
	errs, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	return NewHandler(newTestService(t, store), errs)
}

// apiPage is a page a handler would have parsed, for service tests.
func apiPage() api.Page {
	return api.Page{Size: 10}
}
