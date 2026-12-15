// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// fakeStore answers the queries a test exercises. The embedded Querier is nil, so a query a test
// did not stub panics instead of reaching a database.
type fakeStore struct {
	db.Querier

	integration  db.StorageIntegration
	getErr       error
	forUpdateErr error
	refErr       error
	listErr      error
	listParams   *db.ListStorageIntegrationsByTenantParams
	listReverse  *db.ListStorageIntegrationsByTenantReverseParams
	listed       []db.StorageIntegration

	locked  bool
	lockErr error

	quota    db.GetEffectiveTenantQuotasRow
	quotaErr error
	usage    db.GetTenantQuotaUsageRow
	usageErr error

	createErr error
	created   *db.CreateStorageIntegrationParams

	activateErr error
	activated   *db.MarkStorageIntegrationSecretReadyParams

	updateErr error
	updated   *db.UpdateStorageIntegrationByTenantParams

	deleteErr       error
	deleteByTenant  *db.DeleteStorageIntegrationByTenantParams
	deleteCalls     int
	cleanupEnqueued []db.EnqueueSecretCleanupParams
	cleanupCancel   []string

	activeErr error
	activeSet *db.SetStorageIntegrationActiveByTenantParams
}

func newFakeStore() *fakeStore {
	return &fakeStore{quota: db.GetEffectiveTenantQuotasRow{MaxStorageIntegrations: -1}}
}

func (f *fakeStore) LockTenantForStorageIntegrationCreate(context.Context, uuid.UUID) (uuid.UUID, error) {
	f.locked = true
	return uuid.Nil(), f.lockErr
}

func (f *fakeStore) GetStorageIntegrationByTenant(context.Context, db.GetStorageIntegrationByTenantParams) (db.StorageIntegration, error) {
	return f.integration, f.getErr
}

func (f *fakeStore) GetStorageIntegrationByRef(context.Context, db.GetStorageIntegrationByRefParams) (db.StorageIntegration, error) {
	return f.integration, f.refErr
}

func (f *fakeStore) GetStorageIntegrationByTenantForUpdate(context.Context, db.GetStorageIntegrationByTenantForUpdateParams) (db.StorageIntegration, error) {
	return f.integration, f.forUpdateErr
}

func (f *fakeStore) ListStorageIntegrationsByTenant(_ context.Context, arg db.ListStorageIntegrationsByTenantParams) ([]db.StorageIntegration, error) {
	f.listParams = &arg
	return f.listed, f.listErr
}

func (f *fakeStore) ListStorageIntegrationsByTenantReverse(_ context.Context, arg db.ListStorageIntegrationsByTenantReverseParams) ([]db.StorageIntegration, error) {
	f.listReverse = &arg
	return f.listed, f.listErr
}

func (f *fakeStore) CreateStorageIntegration(_ context.Context, arg db.CreateStorageIntegrationParams) (db.StorageIntegration, error) {
	f.created = &arg
	if f.createErr != nil {
		return db.StorageIntegration{}, f.createErr
	}
	return storedWithConfig(db.StorageIntegration{ID: arg.ID, TenantID: arg.TenantID, StorageRef: arg.StorageRef, DisplayName: arg.DisplayName, VaultPath: arg.VaultPath}, arg), nil
}

// storedWithConfig is the row with the configuration a create stored in it, written with the row's
// current credentials, as the queries record it.
func storedWithConfig(row db.StorageIntegration, arg db.CreateStorageIntegrationParams) db.StorageIntegration {
	row.BucketName, row.Region, row.EndpointUrl = &arg.BucketName, &arg.Region, &arg.EndpointUrl
	row.ForcePathStyle, row.AccessKey, row.SecretKeyLength = &arg.ForcePathStyle, &arg.AccessKey, &arg.SecretKeyLength
	path := row.VaultPath
	row.ConfigVaultPath = &path
	return row
}

func (f *fakeStore) MarkStorageIntegrationSecretReady(_ context.Context, arg db.MarkStorageIntegrationSecretReadyParams) (db.StorageIntegration, error) {
	f.activated = &arg
	if f.activateErr != nil {
		return db.StorageIntegration{}, f.activateErr
	}
	active, present := true, true
	row := db.StorageIntegration{ID: arg.ID, TenantID: arg.TenantID, VaultPath: arg.VaultPath, IsActive: &active, SecretPresent: present}
	if f.created != nil {
		row.StorageRef, row.DisplayName = f.created.StorageRef, f.created.DisplayName
		row = storedWithConfig(row, *f.created)
	}
	return row, nil
}

func (f *fakeStore) UpdateStorageIntegrationByTenant(_ context.Context, arg db.UpdateStorageIntegrationByTenantParams) (db.StorageIntegration, error) {
	f.updated = &arg
	if f.updateErr != nil {
		return db.StorageIntegration{}, f.updateErr
	}
	return db.StorageIntegration{ID: arg.ID, TenantID: arg.TenantID, DisplayName: arg.DisplayName, VaultPath: arg.VaultPath, SecretPresent: true}, nil
}

func (f *fakeStore) DeleteStorageIntegrationByTenant(_ context.Context, arg db.DeleteStorageIntegrationByTenantParams) (db.StorageIntegration, error) {
	f.deleteByTenant = &arg
	f.deleteCalls++
	return f.integration, f.deleteErr
}

func (f *fakeStore) SetStorageIntegrationActiveByTenant(_ context.Context, arg db.SetStorageIntegrationActiveByTenantParams) (db.StorageIntegration, error) {
	f.activeSet = &arg
	if f.activeErr != nil {
		return db.StorageIntegration{}, f.activeErr
	}
	return db.StorageIntegration{ID: arg.ID, TenantID: arg.TenantID, IsActive: arg.IsActive}, nil
}

func (f *fakeStore) EnqueueSecretCleanup(_ context.Context, arg db.EnqueueSecretCleanupParams) error {
	f.cleanupEnqueued = append(f.cleanupEnqueued, arg)
	return nil
}

func (f *fakeStore) CancelSecretCleanup(_ context.Context, vaultPath string) error {
	f.cleanupCancel = append(f.cleanupCancel, vaultPath)
	return nil
}

func (f *fakeStore) GetEffectiveTenantQuotas(context.Context, uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	return f.quota, f.quotaErr
}

func (f *fakeStore) GetTenantQuotaUsage(context.Context, uuid.UUID) (db.GetTenantQuotaUsageRow, error) {
	return f.usage, f.usageErr
}

// fakeTx runs the callback against the same fake the service reads through.
type fakeTx struct{ q db.Querier }

func (f fakeTx) RunInTx(_ context.Context, fn func(db.Querier) error) error { return fn(f.q) }

// fakeSecrets stands in for the OpenBao store and remembers what was written and removed.
type fakeSecrets struct {
	put    map[string]secrets.StorageIntegrationSecret
	putErr error
	getErr error
	// stored is what a read returns, and reads counts the reads.
	stored    secrets.StorageIntegrationSecret
	reads     int
	deleteErr error
	deleted   []string
}

func (f *fakeSecrets) PutStorageIntegration(_ context.Context, _ uuid.UUID, ref string, secret secrets.StorageIntegrationSecret) (string, error) {
	if f.putErr != nil {
		return "", f.putErr
	}
	if f.put == nil {
		f.put = map[string]secrets.StorageIntegrationSecret{}
	}
	f.put[ref] = secret
	return ref + "#v=1", nil
}

func (f *fakeSecrets) GetStorageIntegration(_ context.Context, _ uuid.UUID, _ string) (secrets.StorageIntegrationSecret, error) {
	f.reads++
	if f.getErr != nil {
		return secrets.StorageIntegrationSecret{}, f.getErr
	}
	return f.stored, nil
}

func (f *fakeSecrets) DeleteStorageIntegration(_ context.Context, _ uuid.UUID, ref string) error {
	f.deleted = append(f.deleted, ref)
	return f.deleteErr
}

func newTestService(t *testing.T, store *fakeStore, secretStore *fakeSecrets) *Service {
	t.Helper()
	svc, err := NewService(Options{
		Store: store, Tx: fakeTx{q: store}, Secrets: secretStore, Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	return svc
}

func validInput() Input {
	return Input{
		DisplayName: "  Archive  ", AccessKey: "access", SecretKey: "secret",
		BucketName: " bucket ", Region: " us-east-1 ", EndpointURL: "https://s3.example.com/",
		ForcePathStyle: true,
	}
}

func TestCreateStoresCredentialsOutsidePostgres(t *testing.T) {
	store, secretStore := newFakeStore(), &fakeSecrets{}
	svc := newTestService(t, store, secretStore)
	workspace := tenant.Tenant{ID: uuid.New()}

	row, err := svc.Create(context.Background(), workspace, CreateInput{StorageRef: "archive", Input: validInput()})
	require.NoError(t, err)

	staging := store.created.VaultPath
	assert.True(t, strings.HasPrefix(staging, "tenants/"+workspace.ID.String()+"/resources/storage-integrations/"+store.created.ID.String()+"/versions/"))
	assert.Equal(t, "archive", store.created.StorageRef)
	assert.Equal(t, "Archive", store.created.DisplayName, "the display name is trimmed before it is stored")

	secret, ok := secretStore.put[staging]
	require.True(t, ok, "the credentials are written to the secret store")
	assert.Equal(t, "access", secret.AccessKey)
	assert.Equal(t, "secret", secret.SecretKey)
	assert.Equal(t, "bucket", secret.BucketName)
	assert.Equal(t, "us-east-1", secret.Region)
	assert.Equal(t, "https://s3.example.com", secret.EndpointURL, "the endpoint loses its trailing slash")
	assert.True(t, secret.ForcePathStyle)

	assert.Equal(t, staging+"#v=1", store.activated.VaultPath, "the row keeps the versioned secret reference")
	assert.Equal(t, []string{staging}, store.cleanupCancel, "the staged cleanup is cancelled once the secret is ready")
	require.Len(t, store.cleanupEnqueued, 1)
	assert.Equal(t, resourceKind, store.cleanupEnqueued[0].ResourceKind)
	assert.WithinDuration(t, time.Now().Add(stagedSecretCleanupDelay), store.cleanupEnqueued[0].AvailableAt, time.Minute)

	require.NotNil(t, row.IsActive)
	assert.True(t, *row.IsActive)
	assert.True(t, row.SecretPresent)
}

func TestCreateDiscardsTheRowWhenTheSecretWriteFails(t *testing.T) {
	store, secretStore := newFakeStore(), &fakeSecrets{putErr: errors.New("vault is down")}
	svc := newTestService(t, store, secretStore)
	workspace := tenant.Tenant{ID: uuid.New()}

	_, err := svc.Create(context.Background(), workspace, CreateInput{StorageRef: "archive", Input: validInput()})
	require.Error(t, err)

	require.NotNil(t, store.deleteByTenant, "a create that could not store its secret removes its row")
	assert.Equal(t, store.created.ID, store.deleteByTenant.ID)
	assert.Equal(t, workspace.ID, store.deleteByTenant.TenantID)
	assert.Empty(t, store.activated, "the row is never marked ready")
}

func TestCreateMapsADuplicateRefToConflict(t *testing.T) {
	store := newFakeStore()
	store.createErr = &pgconn.PgError{Code: "23505", ConstraintName: "storage_integrations_tenant_id_storage_ref_key"}
	svc := newTestService(t, store, &fakeSecrets{})

	_, err := svc.Create(context.Background(), tenant.Tenant{ID: uuid.New()}, CreateInput{StorageRef: "archive", Input: validInput()})
	assert.ErrorIs(t, err, ErrAlreadyExists)
}

func TestCreateRefusesPastTheQuota(t *testing.T) {
	store := newFakeStore()
	store.quota.MaxStorageIntegrations = 1
	store.usage.StorageIntegrations = 1
	svc := newTestService(t, store, &fakeSecrets{})

	_, err := svc.Create(context.Background(), tenant.Tenant{ID: uuid.New()}, CreateInput{StorageRef: "archive", Input: validInput()})
	require.ErrorIs(t, err, ErrQuotaExceeded)
	assert.Nil(t, store.created, "no row is written")
}

func TestCreateRejectsAnInvalidStorageRef(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakeSecrets{})

	_, err := svc.Create(context.Background(), tenant.Tenant{ID: uuid.New()}, CreateInput{StorageRef: "-bad", Input: validInput()})
	assert.Error(t, err)
}

func TestUpdateRotatesTheSecretAndQueuesTheOldPath(t *testing.T) {
	store, secretStore := newFakeStore(), &fakeSecrets{}
	workspace, id := tenant.Tenant{ID: uuid.New()}, uuid.New()
	old := "tenants/" + workspace.ID.String() + "/resources/storage-integrations/" + id.String() + "/versions/old"
	store.integration = db.StorageIntegration{ID: id, TenantID: workspace.ID, VaultPath: old}
	svc := newTestService(t, store, secretStore)

	_, err := svc.Update(context.Background(), workspace, id, validInput())
	require.NoError(t, err)

	require.Len(t, secretStore.put, 1)
	var staging string
	for path := range secretStore.put {
		staging = path
	}
	assert.NotEqual(t, old, staging)
	assert.Equal(t, staging+"#v=1", store.updated.VaultPath, "the row moves to the new version")
	assert.Contains(t, store.cleanupCancel, staging, "the staged cleanup of the new path is cancelled")
	require.Len(t, store.cleanupEnqueued, 2)
	assert.Equal(t, old, store.cleanupEnqueued[1].VaultPath, "the previous secret is queued for removal")
	assert.WithinDuration(t, time.Now(), store.cleanupEnqueued[1].AvailableAt, time.Minute)
}

func TestUpdateRemovesTheNewSecretWhenTheRowWent(t *testing.T) {
	store, secretStore := newFakeStore(), &fakeSecrets{}
	workspace, id := tenant.Tenant{ID: uuid.New()}, uuid.New()
	store.integration = db.StorageIntegration{ID: id, TenantID: workspace.ID, VaultPath: "old"}
	store.forUpdateErr = pgx.ErrNoRows
	svc := newTestService(t, store, secretStore)

	_, err := svc.Update(context.Background(), workspace, id, validInput())
	require.ErrorIs(t, err, ErrNotFound)
	require.Len(t, secretStore.deleted, 1, "the secret written for an update that lost its row is removed")
}

func TestGetMapsNoRowsToNotFound(t *testing.T) {
	store := newFakeStore()
	store.getErr = pgx.ErrNoRows
	svc := newTestService(t, store, &fakeSecrets{})

	_, err := svc.Get(context.Background(), tenant.Tenant{ID: uuid.New()}, uuid.New())
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestGetByRefMapsNoRowsToNotFound(t *testing.T) {
	store := newFakeStore()
	store.refErr = pgx.ErrNoRows
	svc := newTestService(t, store, &fakeSecrets{})

	_, err := svc.GetByRef(context.Background(), tenant.Tenant{ID: uuid.New()}, "archive")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestSetActiveRequiresTheCredentials(t *testing.T) {
	store, secretStore := newFakeStore(), &fakeSecrets{getErr: errors.New("secret not found")}
	id := uuid.New()
	store.integration = db.StorageIntegration{ID: id, VaultPath: "somewhere"}
	svc := newTestService(t, store, secretStore)

	_, err := svc.SetActive(context.Background(), tenant.Tenant{ID: uuid.New()}, id, true)
	require.Error(t, err)
	assert.Nil(t, store.activeSet, "a row whose credentials are gone is not activated")
}

func TestSetActiveMapsAReferenceToConflict(t *testing.T) {
	store := newFakeStore()
	id := uuid.New()
	store.integration = db.StorageIntegration{ID: id, VaultPath: "somewhere"}
	store.activeErr = &pgconn.PgError{Code: "23503", ConstraintName: constraintReferenced}
	svc := newTestService(t, store, &fakeSecrets{})

	_, err := svc.SetActive(context.Background(), tenant.Tenant{ID: uuid.New()}, id, false)
	assert.ErrorIs(t, err, ErrReferencedDeactivate)
}

func TestDeleteQueuesTheSecretForCleanup(t *testing.T) {
	store := newFakeStore()
	workspace, id := tenant.Tenant{ID: uuid.New()}, uuid.New()
	path := "tenants/" + workspace.ID.String() + "/resources/storage-integrations/" + id.String() + "/versions/current"
	store.integration = db.StorageIntegration{ID: id, TenantID: workspace.ID, VaultPath: path}
	svc := newTestService(t, store, &fakeSecrets{})

	require.NoError(t, svc.Delete(context.Background(), workspace, id))
	require.Len(t, store.cleanupEnqueued, 1)
	assert.Equal(t, path, store.cleanupEnqueued[0].VaultPath)
	assert.Equal(t, resourceKind, store.cleanupEnqueued[0].ResourceKind)
	assert.WithinDuration(t, time.Now(), store.cleanupEnqueued[0].AvailableAt, time.Minute)
}

func TestDeleteMapsAReferenceToConflict(t *testing.T) {
	store := newFakeStore()
	workspace, id := tenant.Tenant{ID: uuid.New()}, uuid.New()
	store.integration = db.StorageIntegration{ID: id, TenantID: workspace.ID, VaultPath: "somewhere"}
	store.deleteErr = &pgconn.PgError{Code: "23503", ConstraintName: constraintReferenced}
	svc := newTestService(t, store, &fakeSecrets{})

	assert.ErrorIs(t, svc.Delete(context.Background(), workspace, id), ErrReferencedDelete)
}

func TestListPagesByDisplayNameAndID(t *testing.T) {
	store := newFakeStore()
	store.listed = []db.StorageIntegration{
		{ID: uuid.New(), DisplayName: "alpha"}, {ID: uuid.New(), DisplayName: "bravo"}, {ID: uuid.New(), DisplayName: "charlie"},
	}
	svc := newTestService(t, store, &fakeSecrets{})
	workspace := tenant.Tenant{ID: uuid.New()}

	page, err := ParsePage(workspace, 2, "")
	require.NoError(t, err)
	first, tokens, err := api.Paginate(store.listed, page, func(row db.StorageIntegration) []string {
		return []string{row.DisplayName, row.ID.String()}
	})
	require.NoError(t, err)
	require.Len(t, first, 2)
	require.NotEmpty(t, tokens.Next)

	next, err := ParsePage(workspace, 2, tokens.Next)
	require.NoError(t, err)
	_, err = svc.List(context.Background(), workspace, next)
	require.NoError(t, err)
	assert.True(t, store.listParams.HasCursor)
	assert.Equal(t, "bravo", store.listParams.AfterDisplayName)
	assert.Equal(t, first[1].ID, store.listParams.AfterID)
	assert.Equal(t, int32(3), store.listParams.Limit)
}

func TestListReadsAPreviousOrLastPageBackwards(t *testing.T) {
	store := newFakeStore()
	store.listed = []db.StorageIntegration{
		{ID: uuid.New(), DisplayName: "alpha"}, {ID: uuid.New(), DisplayName: "bravo"}, {ID: uuid.New(), DisplayName: "charlie"},
	}
	svc := newTestService(t, store, &fakeSecrets{})
	workspace := tenant.Tenant{ID: uuid.New()}

	page, err := ParsePage(workspace, 2, "")
	require.NoError(t, err)
	_, tokens, err := api.Paginate(store.listed, page, func(row db.StorageIntegration) []string {
		return []string{row.DisplayName, row.ID.String()}
	})
	require.NoError(t, err)
	require.NotEmpty(t, tokens.Last, "a page with more rows offers the last page")

	last, err := ParsePage(workspace, 2, tokens.Last)
	require.NoError(t, err)
	_, err = svc.List(context.Background(), workspace, last)
	require.NoError(t, err)
	require.NotNil(t, store.listReverse, "a last-page token reads backwards")
	assert.False(t, store.listReverse.HasCursor)
	assert.Equal(t, int32(3), store.listReverse.Limit)
}

func TestListRejectsAMalformedCursor(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakeSecrets{})
	page := api.Page{Size: 2, Cursor: []string{"alpha", "not-a-uuid"}}

	_, err := svc.List(context.Background(), tenant.Tenant{ID: uuid.New()}, page)
	assert.ErrorIs(t, err, api.ErrInvalidPageToken)
}
