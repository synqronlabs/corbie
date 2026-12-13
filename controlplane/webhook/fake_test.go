// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// fakeStore is the resource's store with the queries a test exercises. Each method records the call
// it received and answers from the fixture's row; a test overrides the fields it needs to fail or
// vary.
type fakeStore struct {
	row        db.WebhookEndpoint
	readErr    error
	lockErr    error
	createErr  error
	writeErr   error
	deleteErr  error
	countErr   error
	enqueueErr error
	quotaErr   error
	references int64
	quotas     db.GetEffectiveTenantQuotasRow
	usage      db.GetTenantQuotaUsageRow

	created       db.CreateWebhookEndpointParams
	updated       db.UpdateWebhookEndpointByTenantParams
	active        db.SetWebhookEndpointActiveByTenantParams
	credential    db.SetWebhookEndpointCredentialByTenantParams
	rotated       db.RotateWebhookEndpointSecretByTenantParams
	deleted       []db.DeleteWebhookEndpointByTenantParams
	listed        db.ListWebhookEndpointsByTenantParams
	listedReverse db.ListWebhookEndpointsByTenantReverseParams
	enqueued      []db.EnqueueSecretCleanupParams
	cancelled     []string
	creates       int
}

func (f *fakeStore) LockTenantForWebhookEndpointCreate(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	if f.lockErr != nil {
		return uuid.Nil(), f.lockErr
	}
	return id, nil
}

func (f *fakeStore) CreateWebhookEndpoint(_ context.Context, arg db.CreateWebhookEndpointParams) (db.WebhookEndpoint, error) {
	f.created, f.creates = arg, f.creates+1
	if f.createErr != nil {
		return db.WebhookEndpoint{}, f.createErr
	}
	f.row = db.WebhookEndpoint{
		ID: arg.ID, TenantID: arg.TenantID, WebhookRef: arg.WebhookRef, DisplayName: arg.DisplayName,
		TargetUrl: arg.TargetUrl, SigningKid: arg.SigningKid, VaultPath: arg.VaultPath,
		CreatedAt: f.now(), UpdatedAt: f.now(),
	}
	return f.row, nil
}

func (f *fakeStore) GetWebhookEndpointByTenant(context.Context, db.GetWebhookEndpointByTenantParams) (db.WebhookEndpoint, error) {
	if f.readErr != nil {
		return db.WebhookEndpoint{}, f.readErr
	}
	return f.row, nil
}

func (f *fakeStore) GetWebhookEndpointByRef(context.Context, db.GetWebhookEndpointByRefParams) (db.WebhookEndpoint, error) {
	if f.readErr != nil {
		return db.WebhookEndpoint{}, f.readErr
	}
	return f.row, nil
}

func (f *fakeStore) GetWebhookEndpointByTenantForUpdate(context.Context, db.GetWebhookEndpointByTenantForUpdateParams) (db.WebhookEndpoint, error) {
	if f.readErr != nil {
		return db.WebhookEndpoint{}, f.readErr
	}
	return f.row, nil
}

func (f *fakeStore) ListWebhookEndpointsByTenant(_ context.Context, arg db.ListWebhookEndpointsByTenantParams) ([]db.WebhookEndpoint, error) {
	f.listed = arg
	if f.readErr != nil {
		return nil, f.readErr
	}
	return []db.WebhookEndpoint{f.row}, nil
}

func (f *fakeStore) ListWebhookEndpointsByTenantReverse(_ context.Context, arg db.ListWebhookEndpointsByTenantReverseParams) ([]db.WebhookEndpoint, error) {
	f.listedReverse = arg
	if f.readErr != nil {
		return nil, f.readErr
	}
	return []db.WebhookEndpoint{f.row}, nil
}

func (f *fakeStore) MarkWebhookEndpointSecretReady(_ context.Context, arg db.MarkWebhookEndpointSecretReadyParams) (db.WebhookEndpoint, error) {
	if f.writeErr != nil {
		return db.WebhookEndpoint{}, f.writeErr
	}
	f.row.VaultPath, f.row.SecretPresent, f.row.IsActive = arg.VaultPath, true, true
	f.row.UpdatedAt = f.now()
	return f.row, nil
}

func (f *fakeStore) RotateWebhookEndpointSecretByTenant(_ context.Context, arg db.RotateWebhookEndpointSecretByTenantParams) (db.WebhookEndpoint, error) {
	f.rotated = arg
	if f.writeErr != nil {
		return db.WebhookEndpoint{}, f.writeErr
	}
	f.row.SigningKid, f.row.VaultPath, f.row.SecretPresent = arg.SigningKid, arg.VaultPath, true
	return f.row, nil
}

func (f *fakeStore) UpdateWebhookEndpointByTenant(_ context.Context, arg db.UpdateWebhookEndpointByTenantParams) (db.WebhookEndpoint, error) {
	f.updated = arg
	if f.writeErr != nil {
		return db.WebhookEndpoint{}, f.writeErr
	}
	f.row.DisplayName, f.row.TargetUrl = arg.DisplayName, arg.TargetUrl
	return f.row, nil
}

func (f *fakeStore) SetWebhookEndpointActiveByTenant(_ context.Context, arg db.SetWebhookEndpointActiveByTenantParams) (db.WebhookEndpoint, error) {
	f.active = arg
	if f.writeErr != nil {
		return db.WebhookEndpoint{}, f.writeErr
	}
	f.row.IsActive, f.row.SecretPresent = arg.IsActive, true
	return f.row, nil
}

func (f *fakeStore) SetWebhookEndpointCredentialByTenant(_ context.Context, arg db.SetWebhookEndpointCredentialByTenantParams) (db.WebhookEndpoint, error) {
	f.credential = arg
	if f.writeErr != nil {
		return db.WebhookEndpoint{}, f.writeErr
	}
	f.row.CredentialHeader, f.row.CredentialVaultPath = arg.CredentialHeader, arg.CredentialVaultPath
	return f.row, nil
}

func (f *fakeStore) ClearWebhookEndpointCredentialByTenant(context.Context, db.ClearWebhookEndpointCredentialByTenantParams) (db.WebhookEndpoint, error) {
	if f.writeErr != nil {
		return db.WebhookEndpoint{}, f.writeErr
	}
	f.row.CredentialHeader, f.row.CredentialVaultPath = nil, nil
	return f.row, nil
}

func (f *fakeStore) DeleteWebhookEndpointByTenant(_ context.Context, arg db.DeleteWebhookEndpointByTenantParams) (db.WebhookEndpoint, error) {
	f.deleted = append(f.deleted, arg)
	if f.deleteErr != nil {
		return db.WebhookEndpoint{}, f.deleteErr
	}
	return f.row, nil
}

func (f *fakeStore) CountWebhookEndpointReferences(context.Context, db.CountWebhookEndpointReferencesParams) (int64, error) {
	if f.countErr != nil {
		return 0, f.countErr
	}
	return f.references, nil
}

func (f *fakeStore) EnqueueSecretCleanup(_ context.Context, arg db.EnqueueSecretCleanupParams) error {
	f.enqueued = append(f.enqueued, arg)
	return f.enqueueErr
}

func (f *fakeStore) CancelSecretCleanup(_ context.Context, vaultPath string) error {
	f.cancelled = append(f.cancelled, vaultPath)
	return nil
}

func (f *fakeStore) GetEffectiveTenantQuotas(context.Context, uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	return f.quotas, f.quotaErr
}

func (f *fakeStore) GetTenantQuotaUsage(context.Context, uuid.UUID) (db.GetTenantQuotaUsageRow, error) {
	return f.usage, f.quotaErr
}

// now is the fixture's clock, so a recorded row carries a stable creation time.
var fixtureNow = time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)

func (f *fakeStore) now() time.Time { return fixtureNow }

// fakeTx runs a transaction closure against a querier that forwards to the fake store. The embedded
// Querier makes the querier satisfy db.Querier; only the methods a transaction calls are overridden.
type fakeTx struct{ store *fakeStore }

func (f fakeTx) RunInTx(_ context.Context, fn func(db.Querier) error) error {
	return fn(fakeQuerier{store: f.store})
}

type fakeQuerier struct {
	db.Querier
	store *fakeStore
}

func (q fakeQuerier) LockTenantForWebhookEndpointCreate(ctx context.Context, id uuid.UUID) (uuid.UUID, error) {
	return q.store.LockTenantForWebhookEndpointCreate(ctx, id)
}

func (q fakeQuerier) CreateWebhookEndpoint(ctx context.Context, arg db.CreateWebhookEndpointParams) (db.WebhookEndpoint, error) {
	return q.store.CreateWebhookEndpoint(ctx, arg)
}

func (q fakeQuerier) MarkWebhookEndpointSecretReady(ctx context.Context, arg db.MarkWebhookEndpointSecretReadyParams) (db.WebhookEndpoint, error) {
	return q.store.MarkWebhookEndpointSecretReady(ctx, arg)
}

func (q fakeQuerier) RotateWebhookEndpointSecretByTenant(ctx context.Context, arg db.RotateWebhookEndpointSecretByTenantParams) (db.WebhookEndpoint, error) {
	return q.store.RotateWebhookEndpointSecretByTenant(ctx, arg)
}

func (q fakeQuerier) SetWebhookEndpointCredentialByTenant(ctx context.Context, arg db.SetWebhookEndpointCredentialByTenantParams) (db.WebhookEndpoint, error) {
	return q.store.SetWebhookEndpointCredentialByTenant(ctx, arg)
}

func (q fakeQuerier) ClearWebhookEndpointCredentialByTenant(ctx context.Context, arg db.ClearWebhookEndpointCredentialByTenantParams) (db.WebhookEndpoint, error) {
	return q.store.ClearWebhookEndpointCredentialByTenant(ctx, arg)
}

func (q fakeQuerier) GetWebhookEndpointByTenantForUpdate(ctx context.Context, arg db.GetWebhookEndpointByTenantForUpdateParams) (db.WebhookEndpoint, error) {
	return q.store.GetWebhookEndpointByTenantForUpdate(ctx, arg)
}

func (q fakeQuerier) DeleteWebhookEndpointByTenant(ctx context.Context, arg db.DeleteWebhookEndpointByTenantParams) (db.WebhookEndpoint, error) {
	return q.store.DeleteWebhookEndpointByTenant(ctx, arg)
}

func (q fakeQuerier) CountWebhookEndpointReferences(ctx context.Context, arg db.CountWebhookEndpointReferencesParams) (int64, error) {
	return q.store.CountWebhookEndpointReferences(ctx, arg)
}

func (q fakeQuerier) EnqueueSecretCleanup(ctx context.Context, arg db.EnqueueSecretCleanupParams) error {
	return q.store.EnqueueSecretCleanup(ctx, arg)
}

func (q fakeQuerier) CancelSecretCleanup(ctx context.Context, vaultPath string) error {
	return q.store.CancelSecretCleanup(ctx, vaultPath)
}

func (q fakeQuerier) GetEffectiveTenantQuotas(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	return q.store.GetEffectiveTenantQuotas(ctx, tenantID)
}

func (q fakeQuerier) GetTenantQuotaUsage(ctx context.Context, tenantID uuid.UUID) (db.GetTenantQuotaUsageRow, error) {
	return q.store.GetTenantQuotaUsage(ctx, tenantID)
}

// fakeSecrets is the OpenBao store. It keeps what was written so a test can assert the value lives
// there and nowhere else.
type fakeSecrets struct {
	signing     map[string]secrets.WebhookEndpointSecret
	credentials map[string]string
	deleted     []string
	putErr      error
}

func newFakeSecrets() *fakeSecrets {
	return &fakeSecrets{
		signing:     map[string]secrets.WebhookEndpointSecret{},
		credentials: map[string]string{},
	}
}

func (f *fakeSecrets) PutWebhookEndpoint(_ context.Context, _ uuid.UUID, path string, secret secrets.WebhookEndpointSecret) (string, error) {
	if f.putErr != nil {
		return "", f.putErr
	}
	ref := path + "#v=1"
	f.signing[ref] = secret
	return ref, nil
}

func (f *fakeSecrets) PutWebhookEndpointCredential(_ context.Context, _ uuid.UUID, path, value string) (string, error) {
	if f.putErr != nil {
		return "", f.putErr
	}
	ref := path + "#v=1"
	f.credentials[ref] = value
	return ref, nil
}

func (f *fakeSecrets) DeletePath(_ context.Context, ref string) error {
	f.deleted = append(f.deleted, ref)
	return nil
}

// fakeResolver answers a target URL's host lookup without the network.
type fakeResolver struct {
	addrs map[string][]netip.Addr
	err   error
}

func (f fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.addrs[host], nil
}

// publicResolver resolves example.com to its documented public address.
func publicResolver() fakeResolver {
	return fakeResolver{addrs: map[string][]netip.Addr{
		"example.com": {netip.MustParseAddr("93.184.216.34")},
	}}
}

// fixture is a Service over fake storage, with one active endpoint that has a signing secret.
type fixture struct {
	store   *fakeStore
	secrets *fakeSecrets
	svc     *Service
	tenant  tenant.Tenant
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	endpointID := uuid.New()
	row := db.WebhookEndpoint{
		ID: endpointID, TenantID: workspace.ID, WebhookRef: "risk", DisplayName: "Risk",
		TargetUrl: "https://example.com/hooks/risk", SigningKid: "whk_old",
		VaultPath: signingVersionPath(workspace.ID, endpointID, uuid.New()) + "#v=1",
		IsActive:  true, SecretPresent: true, CreatedAt: fixtureNow, UpdatedAt: fixtureNow,
	}
	store := &fakeStore{row: row, quotas: db.GetEffectiveTenantQuotasRow{MaxHTTPEndpoints: -1}}
	secrets := newFakeSecrets()
	svc, err := NewService(Options{
		Store: store, Tx: fakeTx{store: store}, Secrets: secrets, Resolver: publicResolver(),
		Now: func() time.Time { return fixtureNow }, Logger: discardLogger(),
	})
	require.NoError(t, err)
	return &fixture{store: store, secrets: secrets, svc: svc, tenant: workspace}
}

// newValidationService is a Service whose only job is validating a target URL.
func newValidationService(t *testing.T, resolver Resolver, allowPrivate bool) *Service {
	t.Helper()
	store := &fakeStore{quotas: db.GetEffectiveTenantQuotasRow{MaxHTTPEndpoints: -1}}
	svc, err := NewService(Options{
		Store: store, Tx: fakeTx{store: store}, Secrets: newFakeSecrets(), Resolver: resolver,
		AllowPrivate: allowPrivate, Now: func() time.Time { return fixtureNow },
		Logger: discardLogger(),
	})
	require.NoError(t, err)
	return svc
}

// referenceViolation is the error the reference trigger raises when a published routing script still
// names a resource.
func referenceViolation() error {
	return &pgconn.PgError{Code: foreignKeyViolation, ConstraintName: constraintReferenced}
}

// discardLogger drops everything, for a Service that has nothing to say.
func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

// errorsTable is the resource's error mapping as the server builds it.
func errorsTable(t *testing.T) *api.Errors {
	t.Helper()
	problems, err := api.NewErrors(discardLogger(), Errors)
	require.NoError(t, err)
	return problems
}
