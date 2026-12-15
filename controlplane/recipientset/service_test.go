// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"context"
	"errors"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// noTx refuses a transaction; a read test that reaches it has a bug.
type noTx struct{}

func (noTx) RunInTx(context.Context, func(db.Querier) error) error {
	panic("transaction not expected")
}

// fakeStore answers the reads and deletes a test exercises, recording what it was asked.
type fakeStore struct {
	set    db.RecipientSet
	setErr error

	rows []db.RecipientSet

	listAll             []db.ListRecipientSetsByTenantParams
	listAllReverse      []db.ListRecipientSetsByTenantReverseParams
	listFiltered        []db.ListFilteredRecipientSetsByTenantParams
	listFilteredReverse []db.ListFilteredRecipientSetsByTenantReverseParams

	memberRows            []db.RecipientSetMember
	memberAll             []db.ListRecipientSetMembersParams
	memberAllReverse      []db.ListRecipientSetMembersReverseParams
	memberFiltered        []db.ListFilteredRecipientSetMembersParams
	memberFilteredReverse []db.ListFilteredRecipientSetMembersReverseParams

	updateParams db.UpdateRecipientSetParams
	updateErr    error

	deleteParams db.DeleteRecipientSetParams
	deleteErr    error

	deleteMemberParams db.DeleteRecipientSetMemberParams
	deleteMemberErr    error

	deleteMembersParams []db.DeleteRecipientSetMembersParams
	deletedRows         []db.RecipientSetMember
	deleteMembersErr    error
}

func (f *fakeStore) GetRecipientSetByRef(context.Context, db.GetRecipientSetByRefParams) (db.RecipientSet, error) {
	return f.set, f.setErr
}

func (f *fakeStore) ListRecipientSetsByTenant(_ context.Context, arg db.ListRecipientSetsByTenantParams) ([]db.RecipientSet, error) {
	f.listAll = append(f.listAll, arg)
	return f.rows, nil
}

func (f *fakeStore) ListRecipientSetsByTenantReverse(_ context.Context, arg db.ListRecipientSetsByTenantReverseParams) ([]db.RecipientSet, error) {
	f.listAllReverse = append(f.listAllReverse, arg)
	return f.rows, nil
}

func (f *fakeStore) ListFilteredRecipientSetsByTenant(_ context.Context, arg db.ListFilteredRecipientSetsByTenantParams) ([]db.RecipientSet, error) {
	f.listFiltered = append(f.listFiltered, arg)
	return f.rows, nil
}

func (f *fakeStore) ListFilteredRecipientSetsByTenantReverse(_ context.Context, arg db.ListFilteredRecipientSetsByTenantReverseParams) ([]db.RecipientSet, error) {
	f.listFilteredReverse = append(f.listFilteredReverse, arg)
	return f.rows, nil
}

func (f *fakeStore) UpdateRecipientSet(_ context.Context, arg db.UpdateRecipientSetParams) (db.RecipientSet, error) {
	f.updateParams = arg
	return f.set, f.updateErr
}

func (f *fakeStore) DeleteRecipientSet(_ context.Context, arg db.DeleteRecipientSetParams) (db.RecipientSet, error) {
	f.deleteParams = arg
	return f.set, f.deleteErr
}

func (f *fakeStore) ListRecipientSetMembers(_ context.Context, arg db.ListRecipientSetMembersParams) ([]db.RecipientSetMember, error) {
	f.memberAll = append(f.memberAll, arg)
	return f.memberRows, nil
}

func (f *fakeStore) ListRecipientSetMembersReverse(_ context.Context, arg db.ListRecipientSetMembersReverseParams) ([]db.RecipientSetMember, error) {
	f.memberAllReverse = append(f.memberAllReverse, arg)
	return f.memberRows, nil
}

func (f *fakeStore) ListFilteredRecipientSetMembers(_ context.Context, arg db.ListFilteredRecipientSetMembersParams) ([]db.RecipientSetMember, error) {
	f.memberFiltered = append(f.memberFiltered, arg)
	return f.memberRows, nil
}

func (f *fakeStore) ListFilteredRecipientSetMembersReverse(_ context.Context, arg db.ListFilteredRecipientSetMembersReverseParams) ([]db.RecipientSetMember, error) {
	f.memberFilteredReverse = append(f.memberFilteredReverse, arg)
	return f.memberRows, nil
}

func (f *fakeStore) DeleteRecipientSetMember(_ context.Context, arg db.DeleteRecipientSetMemberParams) (db.RecipientSetMember, error) {
	f.deleteMemberParams = arg
	return db.RecipientSetMember{}, f.deleteMemberErr
}

func (f *fakeStore) DeleteRecipientSetMembers(_ context.Context, arg db.DeleteRecipientSetMembersParams) ([]db.RecipientSetMember, error) {
	f.deleteMembersParams = append(f.deleteMembersParams, arg)
	return f.deletedRows, f.deleteMembersErr
}

// fakeWrite is the transaction side of a write: the locked workspace, the generated queries, and
// the limits they are checked against.
type fakeWrite struct {
	lockErr   error
	set       db.RecipientSet
	setErr    error
	existing  []string
	createErr error
	created   db.RecipientSet
	addErr    error
	added     []db.RecipientSetMember

	createParams *db.CreateRecipientSetParams
	addParams    *db.AddRecipientSetMembersParams

	quotas    db.GetEffectiveTenantQuotasRow
	quotasErr error
	usage     db.GetTenantQuotaUsageRow
	usageErr  error
	member    int64
	memberErr error
}

func (f *fakeWrite) LockTenantForRecipientSetMutation(context.Context, uuid.UUID) (uuid.UUID, error) {
	return uuid.Nil(), f.lockErr
}

func (f *fakeWrite) GetRecipientSetByRef(context.Context, db.GetRecipientSetByRefParams) (db.RecipientSet, error) {
	return f.set, f.setErr
}

func (f *fakeWrite) CreateRecipientSet(_ context.Context, arg db.CreateRecipientSetParams) (db.RecipientSet, error) {
	f.createParams = &arg
	return f.created, f.createErr
}

func (f *fakeWrite) ListExistingRecipientSetMembers(context.Context, db.ListExistingRecipientSetMembersParams) ([]string, error) {
	return f.existing, nil
}

func (f *fakeWrite) AddRecipientSetMembers(_ context.Context, arg db.AddRecipientSetMembersParams) ([]db.RecipientSetMember, error) {
	f.addParams = &arg
	return f.added, f.addErr
}

func (f *fakeWrite) GetEffectiveTenantQuotas(context.Context, uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	return f.quotas, f.quotasErr
}

func (f *fakeWrite) GetTenantQuotaUsage(context.Context, uuid.UUID) (db.GetTenantQuotaUsageRow, error) {
	return f.usage, f.usageErr
}

func (f *fakeWrite) CountListenerCredentialsByListener(context.Context, uuid.UUID) (int64, error) {
	return 0, nil
}

func (f *fakeWrite) CountWebhookSubscriptionsByListener(context.Context, uuid.UUID) (int64, error) {
	return 0, nil
}

func (f *fakeWrite) CountIPAddressesByPool(context.Context, *uuid.UUID) (int64, error) {
	return 0, nil
}

func (f *fakeWrite) ListDedicatedIPLeasesByPool(context.Context, uuid.UUID) ([]db.DedicatedIpLease, error) {
	return nil, nil
}

func (f *fakeWrite) CountRecipientSetMembers(context.Context, uuid.UUID) (int64, error) {
	return f.member, f.memberErr
}

// fakeTx runs a write against a fake query set, or fails it outright for a handler test.
type fakeTx struct {
	q   writeQueries
	err error
}

func (f fakeTx) RunInTx(_ context.Context, fn func(writeQueries) error) error {
	if f.err != nil {
		return f.err
	}
	return fn(f.q)
}

func newTestService(t *testing.T, store Store) *Service {
	t.Helper()
	svc, err := NewService(Options{Store: store, Tx: noTx{}})
	require.NoError(t, err)
	return svc
}

// newWriteService is a Service whose writes run against q instead of a database.
func newWriteService(t *testing.T, store Store, q writeQueries) *Service {
	t.Helper()
	svc := newTestService(t, store)
	svc.tx = fakeTx{q: q}
	return svc
}

func stringPtr(value string) *string { return &value }

func TestNewServiceRequiresItsDependencies(t *testing.T) {
	_, err := NewService(Options{})
	require.Error(t, err)
	_, err = NewService(Options{Store: &fakeStore{}})
	require.Error(t, err, "the transaction runner is required")
	_, err = NewService(Options{Tx: noTx{}})
	require.Error(t, err, "the store is required")
}

func TestCreateRejectsAnUnusableSetReference(t *testing.T) {
	svc := newTestService(t, &fakeStore{})
	_, err := svc.Create(context.Background(), tenant.Tenant{ID: uuid.New()}, CreateInput{SetRef: "not allowed!"})
	require.Error(t, err)
	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Contains(t, err.Error(), "set_ref must start with a letter or digit")
}

func TestCreateRejectsOverlongMetadata(t *testing.T) {
	svc := newTestService(t, &fakeStore{})
	long := make([]rune, maxDescriptionRunes+1)
	for i := range long {
		long[i] = 'a'
	}
	_, err := svc.Create(context.Background(), tenant.Tenant{ID: uuid.New()}, CreateInput{
		SetRef: "priority", Description: stringPtr(string(long)),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "4096 characters or fewer")
}

func TestCreateInTxRefusesAnExistingReference(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	q := &fakeWrite{set: db.RecipientSet{SetRef: "priority"}}
	_, err := createInTx(context.Background(), q, db.CreateRecipientSetParams{TenantID: workspace.ID, SetRef: "priority"})
	require.ErrorIs(t, err, ErrAlreadyExists)
	assert.Nil(t, q.createParams, "nothing is inserted for a reference the workspace already uses")
}

// TestCreateInTxChecksTheSetLimitBeforeInserting carries mxRaven's
// TestTenantQuotaEnforcerRejectsRecipientSetAtLimit: a create at the limit is refused.
func TestCreateInTxChecksTheSetLimitBeforeInserting(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	q := &fakeWrite{
		setErr: pgx.ErrNoRows,
		quotas: db.GetEffectiveTenantQuotasRow{MaxRecipientSets: 2},
		usage:  db.GetTenantQuotaUsageRow{RecipientSets: 2},
	}
	_, err := createInTx(context.Background(), q, db.CreateRecipientSetParams{TenantID: workspace.ID, SetRef: "priority"})
	require.ErrorIs(t, err, ErrSetQuotaExceeded)
	assert.Nil(t, q.createParams)
}

func TestCreateInTxAllowsUpToTheLimit(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	q := &fakeWrite{
		setErr:  pgx.ErrNoRows,
		quotas:  db.GetEffectiveTenantQuotasRow{MaxRecipientSets: 3},
		usage:   db.GetTenantQuotaUsageRow{RecipientSets: 2},
		created: db.RecipientSet{SetRef: "priority"},
	}
	created, err := createInTx(context.Background(), q, db.CreateRecipientSetParams{TenantID: workspace.ID, SetRef: "priority"})
	require.NoError(t, err)
	assert.Equal(t, "priority", created.SetRef)
}

func TestCreateInTxMapsAUniqueViolationToConflict(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	q := &fakeWrite{
		setErr:    pgx.ErrNoRows,
		quotas:    db.GetEffectiveTenantQuotasRow{MaxRecipientSets: -1},
		createErr: &pgconn.PgError{Code: "23505"},
	}
	_, err := createInTx(context.Background(), q, db.CreateRecipientSetParams{TenantID: workspace.ID, SetRef: "priority"})
	require.ErrorIs(t, err, ErrAlreadyExists)
}

func TestCreateInTxMapsAMissingWorkspaceToTenantNotFound(t *testing.T) {
	q := &fakeWrite{lockErr: pgx.ErrNoRows}
	_, err := createInTx(context.Background(), q, db.CreateRecipientSetParams{TenantID: uuid.New(), SetRef: "priority"})
	require.ErrorIs(t, err, tenant.ErrNotFound)
}

func TestGetMapsNoRowsToNotFound(t *testing.T) {
	svc := newTestService(t, &fakeStore{setErr: pgx.ErrNoRows})
	_, err := svc.Get(context.Background(), tenant.Tenant{ID: uuid.New()}, "priority")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestGetTreatsAnUnusableReferenceAsNotFoundWithoutARead(t *testing.T) {
	store := &fakeStore{setErr: errors.New("must not be read")}
	svc := newTestService(t, store)
	_, err := svc.Get(context.Background(), tenant.Tenant{ID: uuid.New()}, "not allowed!")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestUpdateNormalizesAndMapsNoRows(t *testing.T) {
	store := &fakeStore{updateErr: pgx.ErrNoRows}
	svc := newTestService(t, store)
	_, err := svc.Update(context.Background(), tenant.Tenant{ID: uuid.New()}, " priority ", stringPtr("  Priority  "), nil)
	require.ErrorIs(t, err, ErrNotFound)
	assert.Equal(t, "priority", store.updateParams.SetRef)
	assert.Equal(t, "Priority", *store.updateParams.DisplayName)
	assert.Nil(t, store.updateParams.Description)
}

func TestUpdateClearsBlankMetadata(t *testing.T) {
	store := &fakeStore{set: db.RecipientSet{SetRef: "priority"}}
	svc := newTestService(t, store)
	_, err := svc.Update(context.Background(), tenant.Tenant{ID: uuid.New()}, "priority", stringPtr("   "), stringPtr(""))
	require.NoError(t, err)
	assert.Nil(t, store.updateParams.DisplayName)
	assert.Nil(t, store.updateParams.Description)
}

func TestDeleteMapsNoRowsToNotFound(t *testing.T) {
	store := &fakeStore{deleteErr: pgx.ErrNoRows}
	svc := newTestService(t, store)
	err := svc.Delete(context.Background(), tenant.Tenant{ID: uuid.New()}, "priority")
	require.ErrorIs(t, err, ErrNotFound)
	assert.Equal(t, "priority", store.deleteParams.SetRef)
}

func TestDeleteRefusesASetAPublishedScriptDeclares(t *testing.T) {
	store := &fakeStore{deleteErr: &pgconn.PgError{Code: "23503", ConstraintName: constraintReferenced}}
	svc := newTestService(t, store)
	err := svc.Delete(context.Background(), tenant.Tenant{ID: uuid.New()}, "priority")
	require.ErrorIs(t, err, ErrReferenced)
}

func TestDeleteTreatsAnUnusableReferenceAsNotFound(t *testing.T) {
	store := &fakeStore{deleteErr: errors.New("must not be deleted")}
	svc := newTestService(t, store)
	require.ErrorIs(t, svc.Delete(context.Background(), tenant.Tenant{ID: uuid.New()}, "!bad"), ErrNotFound)
	assert.Empty(t, store.deleteParams.SetRef)
}
