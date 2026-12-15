// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

// txRunner runs a transaction closure against the same mock querier, so a transactional path is
// exercised without a database.
type txRunner struct{ queries db.Querier }

// RunInTx implements api.TxRunner.
func (r txRunner) RunInTx(_ context.Context, fn func(db.Querier) error) error { return fn(r.queries) }

// writtenSecret is one credentials write the fake secret store saw.
type writtenSecret struct {
	ref    string
	secret secrets.SMTPRelaySecret
	stored string
}

// fakeSecrets is an in-memory SecretStore that records every call, so a test can see exactly which
// references were written, read, and removed.
type fakeSecrets struct {
	writes  []writtenSecret
	reads   []string
	removed []string
	putErr  error
	getErr  error
	// stored is what a read returns.
	stored secrets.SMTPRelaySecret
}

func (f *fakeSecrets) PutSMTPRelay(_ context.Context, _ uuid.UUID, ref string, secret secrets.SMTPRelaySecret) (string, error) {
	if f.putErr != nil {
		return "", f.putErr
	}
	stored := ref + "#v=1"
	f.writes = append(f.writes, writtenSecret{ref: ref, secret: secret, stored: stored})
	return stored, nil
}

func (f *fakeSecrets) GetSMTPRelay(_ context.Context, _ uuid.UUID, ref string) (secrets.SMTPRelaySecret, error) {
	f.reads = append(f.reads, ref)
	if f.getErr != nil {
		return secrets.SMTPRelaySecret{}, f.getErr
	}
	return f.stored, nil
}

func (f *fakeSecrets) DeleteSMTPRelay(_ context.Context, _ uuid.UUID, ref string) error {
	f.removed = append(f.removed, ref)
	return nil
}

func newMockQuerier(t *testing.T) *dbmocks.MockQuerier {
	t.Helper()
	return dbmocks.NewMockQuerier(t)
}

func newTestService(t *testing.T, q db.Querier, store SecretStore) *Service {
	t.Helper()
	svc, err := NewService(Options{Store: q, Tx: txRunner{queries: q}, Secrets: store, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	return svc
}

func workspace() tenant.Tenant { return tenant.Tenant{ID: uuid.New()} }

func relayRow(tenantID, relayID uuid.UUID, path string) db.SmtpRelay {
	active := true
	return db.SmtpRelay{
		ID: relayID, TenantID: tenantID, RelayRef: "provider-primary", DisplayName: "Primary relay",
		VaultPath: path, IsActive: &active, SecretPresent: true,
	}
}

func validInput() CreateInput { return validCreateInput() }

// constraintError is the pg error a violated constraint returns.
func constraintError(name string) error {
	return &pgconn.PgError{Code: "23505", ConstraintName: name}
}

// expectCreate sets up the reads and writes a create makes: the workspace lock, unlimited quotas,
// the insert, and the staged cleanup.
func expectCreate(t *testing.T, q *dbmocks.MockQuerier, tenantID uuid.UUID, in CreateInput, created *db.SmtpRelay) {
	t.Helper()
	q.EXPECT().LockTenantForSMTPRelayCreate(mock.Anything, tenantID).Return(tenantID, nil).Once()
	q.EXPECT().GetEffectiveTenantQuotas(mock.Anything, tenantID).
		Return(db.GetEffectiveTenantQuotasRow{MaxSmtpRelays: 10}, nil).Once()
	q.EXPECT().GetTenantQuotaUsage(mock.Anything, tenantID).Return(db.GetTenantQuotaUsageRow{}, nil).Once()
	q.EXPECT().CreateSMTPRelay(mock.Anything, mock.AnythingOfType("db.CreateSMTPRelayParams")).
		RunAndReturn(func(_ context.Context, arg db.CreateSMTPRelayParams) (db.SmtpRelay, error) {
			assert.Equal(t, in.RelayRef, arg.RelayRef)
			assert.Equal(t, in.DisplayName, arg.DisplayName)
			assert.Equal(t, in.Host, arg.Host, "the host is stored as written")
			assert.Equal(t, in.Username, arg.Username)
			*created = relayRow(arg.TenantID, arg.ID, arg.VaultPath)
			return *created, nil
		}).Once()
	q.EXPECT().EnqueueSecretCleanup(mock.Anything, mock.AnythingOfType("db.EnqueueSecretCleanupParams")).Return(nil).Once()
	q.EXPECT().MarkSMTPRelaySecretReady(mock.Anything, mock.AnythingOfType("db.MarkSMTPRelaySecretReadyParams")).
		RunAndReturn(func(_ context.Context, arg db.MarkSMTPRelaySecretReadyParams) (db.SmtpRelay, error) {
			ready := *created
			ready.VaultPath = arg.VaultPath
			return ready, nil
		}).Once()
	q.EXPECT().CancelSecretCleanup(mock.Anything, mock.AnythingOfType("string")).Return(nil).Once()
}

func TestCreateWritesCredentialsOnceAndNeverReadsThemBack(t *testing.T) {
	t0 := workspace()
	q, fake := newMockQuerier(t), &fakeSecrets{}
	var created db.SmtpRelay
	expectCreate(t, q, t0.ID, validInput(), &created)

	relay, err := newTestService(t, q, fake).Create(t.Context(), t0, validInput())

	require.NoError(t, err)
	require.Len(t, fake.writes, 1, "credentials are written once")
	assert.Empty(t, fake.reads, "creation never reads the credentials back")
	assert.True(t, strings.HasPrefix(fake.writes[0].ref,
		"tenants/"+t0.ID.String()+"/resources/smtp-relays/"+relay.ID.String()+"/versions/"),
		"every version of a relay's credentials sits under the workspace and the relay")
	assert.Equal(t, "smtp.provider.example", fake.writes[0].secret.Host)
	assert.Equal(t, 587, fake.writes[0].secret.Port)
	assert.Equal(t, fake.writes[0].stored, relay.VaultPath, "the row keeps the versioned reference")
	assert.True(t, *relay.IsActive, "a created relay is active")
}

func TestCreateRemovesTheRowWhenTheSecretWriteFails(t *testing.T) {
	t0 := workspace()
	q, fake := newMockQuerier(t), &fakeSecrets{putErr: assert.AnError}
	var created db.SmtpRelay
	expectCreateWithoutCredentials(t, q, t0.ID, &created)
	q.EXPECT().DeleteSMTPRelayByTenant(mock.Anything, mock.AnythingOfType("db.DeleteSMTPRelayByTenantParams")).
		Return(created, nil).Once()

	_, err := newTestService(t, q, fake).Create(t.Context(), t0, validInput())

	require.Error(t, err)
	assert.Empty(t, fake.removed, "the staged cleanup sweeps the partial write")
}

// expectCreateWithoutCredentials sets up the inserts a create makes before it writes credentials.
func expectCreateWithoutCredentials(t *testing.T, q *dbmocks.MockQuerier, tenantID uuid.UUID, created *db.SmtpRelay) {
	t.Helper()
	q.EXPECT().LockTenantForSMTPRelayCreate(mock.Anything, tenantID).Return(tenantID, nil).Once()
	q.EXPECT().GetEffectiveTenantQuotas(mock.Anything, tenantID).
		Return(db.GetEffectiveTenantQuotasRow{MaxSmtpRelays: 10}, nil).Once()
	q.EXPECT().GetTenantQuotaUsage(mock.Anything, tenantID).Return(db.GetTenantQuotaUsageRow{}, nil).Once()
	q.EXPECT().CreateSMTPRelay(mock.Anything, mock.AnythingOfType("db.CreateSMTPRelayParams")).
		RunAndReturn(func(_ context.Context, arg db.CreateSMTPRelayParams) (db.SmtpRelay, error) {
			*created = relayRow(arg.TenantID, arg.ID, arg.VaultPath)
			return *created, nil
		}).Once()
	q.EXPECT().EnqueueSecretCleanup(mock.Anything, mock.AnythingOfType("db.EnqueueSecretCleanupParams")).Return(nil).Once()
}

func TestCreateRefusesPastTheQuota(t *testing.T) {
	t0 := workspace()
	q := newMockQuerier(t)
	q.EXPECT().LockTenantForSMTPRelayCreate(mock.Anything, t0.ID).Return(t0.ID, nil).Once()
	q.EXPECT().GetEffectiveTenantQuotas(mock.Anything, t0.ID).
		Return(db.GetEffectiveTenantQuotasRow{MaxSmtpRelays: 1}, nil).Once()
	q.EXPECT().GetTenantQuotaUsage(mock.Anything, t0.ID).
		Return(db.GetTenantQuotaUsageRow{SmtpRelays: 1}, nil).Once()

	_, err := newTestService(t, q, &fakeSecrets{}).Create(t.Context(), t0, validInput())

	assert.ErrorIs(t, err, ErrQuotaExceeded)
}

func TestCreateMapsADuplicateReference(t *testing.T) {
	t0 := workspace()
	q := newMockQuerier(t)
	q.EXPECT().LockTenantForSMTPRelayCreate(mock.Anything, t0.ID).Return(t0.ID, nil).Once()
	q.EXPECT().GetEffectiveTenantQuotas(mock.Anything, t0.ID).
		Return(db.GetEffectiveTenantQuotasRow{MaxSmtpRelays: 10}, nil).Once()
	q.EXPECT().GetTenantQuotaUsage(mock.Anything, t0.ID).Return(db.GetTenantQuotaUsageRow{}, nil).Once()
	q.EXPECT().CreateSMTPRelay(mock.Anything, mock.Anything).
		Return(db.SmtpRelay{}, constraintError(constraintRefUnique)).Once()

	_, err := newTestService(t, q, &fakeSecrets{}).Create(t.Context(), t0, validInput())

	assert.ErrorIs(t, err, ErrAlreadyExists)
}

func TestUpdateMovesTheRelayToANewCredentialsVersion(t *testing.T) {
	t0 := workspace()
	relayID, oldPath := uuid.New(), "tenants/old/resources/smtp-relays/x/versions/1"
	current := relayRow(t0.ID, relayID, oldPath)
	q, fake := newMockQuerier(t), &fakeSecrets{}
	q.EXPECT().GetSMTPRelayByTenant(mock.Anything, db.GetSMTPRelayByTenantParams{ID: relayID, TenantID: t0.ID}).
		Return(current, nil).Once()
	var enqueued []db.EnqueueSecretCleanupParams
	q.EXPECT().EnqueueSecretCleanup(mock.Anything, mock.AnythingOfType("db.EnqueueSecretCleanupParams")).
		Run(func(_ context.Context, arg db.EnqueueSecretCleanupParams) { enqueued = append(enqueued, arg) }).
		Return(nil).Times(2)
	q.EXPECT().GetSMTPRelayByTenantForUpdate(mock.Anything, db.GetSMTPRelayByTenantForUpdateParams{ID: relayID, TenantID: t0.ID}).
		Return(current, nil).Once()
	q.EXPECT().UpdateSMTPRelayByTenant(mock.Anything, mock.AnythingOfType("db.UpdateSMTPRelayByTenantParams")).
		RunAndReturn(func(_ context.Context, arg db.UpdateSMTPRelayByTenantParams) (db.SmtpRelay, error) {
			updated := current
			updated.VaultPath = arg.VaultPath
			return updated, nil
		}).Once()
	var cancelled string
	q.EXPECT().CancelSecretCleanup(mock.Anything, mock.AnythingOfType("string")).
		Run(func(_ context.Context, path string) { cancelled = path }).Return(nil).Once()

	updated, err := newTestService(t, q, fake).Update(t.Context(), t0, relayID, UpdateInput{
		DisplayName: "Primary relay", Host: "smtp.provider.example", Port: 465, Username: "u", Password: "p",
	})

	require.NoError(t, err)
	require.Len(t, fake.writes, 1, "an update writes one new version")
	assert.Empty(t, fake.reads)
	require.Len(t, enqueued, 2)
	assert.Equal(t, fake.writes[0].ref, enqueued[0].VaultPath, "the new version is staged before it is written")
	assert.WithinDuration(t, time.Now().Add(stagedCleanupDelay), enqueued[0].AvailableAt, time.Minute)
	assert.Equal(t, oldPath, enqueued[1].VaultPath, "the version it replaces is removed")
	assert.WithinDuration(t, time.Now(), enqueued[1].AvailableAt, time.Minute)
	assert.Equal(t, fake.writes[0].ref, cancelled, "the staged cleanup of the new version is cancelled")
	assert.Equal(t, fake.writes[0].stored, updated.VaultPath)
}

func TestSetActiveChecksCredentialsOnlyWhenTurningARelayOn(t *testing.T) {
	t0 := workspace()
	relayID, path := uuid.New(), "tenants/old/resources/smtp-relays/x/versions/1"
	current := relayRow(t0.ID, relayID, path)

	off := newMockQuerier(t)
	off.EXPECT().GetSMTPRelayByTenant(mock.Anything, mock.Anything).Return(current, nil).Once()
	off.EXPECT().SetSMTPRelayActiveByTenant(mock.Anything, mock.AnythingOfType("db.SetSMTPRelayActiveByTenantParams")).
		Return(current, nil).Once()
	offSecrets := &fakeSecrets{}
	_, err := newTestService(t, off, offSecrets).SetActive(t.Context(), t0, relayID, false)
	require.NoError(t, err)
	assert.Empty(t, offSecrets.reads, "turning a relay off never reads its credentials")

	on := newMockQuerier(t)
	on.EXPECT().GetSMTPRelayByTenant(mock.Anything, mock.Anything).Return(current, nil).Once()
	on.EXPECT().SetSMTPRelayActiveByTenant(mock.Anything, mock.AnythingOfType("db.SetSMTPRelayActiveByTenantParams")).
		Return(current, nil).Once()
	onSecrets := &fakeSecrets{}
	_, err = newTestService(t, on, onSecrets).SetActive(t.Context(), t0, relayID, true)
	require.NoError(t, err)
	assert.Equal(t, []string{path}, onSecrets.reads, "turning a relay on proves its credentials are readable")
}

func TestSetActiveRefusesAnUnreadableCredentialVersion(t *testing.T) {
	t0 := workspace()
	relayID := uuid.New()
	current := relayRow(t0.ID, relayID, "tenants/old/resources/smtp-relays/x/versions/1")
	q := newMockQuerier(t)
	q.EXPECT().GetSMTPRelayByTenant(mock.Anything, mock.Anything).Return(current, nil).Once()

	_, err := newTestService(t, q, &fakeSecrets{getErr: assert.AnError}).SetActive(t.Context(), t0, relayID, true)

	require.ErrorIs(t, err, assert.AnError)
}

func TestSetActiveAndDeleteMapAReferencedRelay(t *testing.T) {
	t0 := workspace()
	relayID := uuid.New()
	current := relayRow(t0.ID, relayID, "tenants/old/resources/smtp-relays/x/versions/1")

	t.Run("deactivation", func(t *testing.T) {
		q := newMockQuerier(t)
		q.EXPECT().GetSMTPRelayByTenant(mock.Anything, mock.Anything).Return(current, nil).Once()
		q.EXPECT().SetSMTPRelayActiveByTenant(mock.Anything, mock.Anything).
			Return(db.SmtpRelay{}, constraintError(constraintReferenced)).Once()

		_, err := newTestService(t, q, &fakeSecrets{}).SetActive(t.Context(), t0, relayID, false)

		assert.ErrorIs(t, err, ErrReferenced)
	})

	t.Run("deletion", func(t *testing.T) {
		q := newMockQuerier(t)
		q.EXPECT().GetSMTPRelayByTenantForUpdate(mock.Anything, mock.Anything).Return(current, nil).Once()
		q.EXPECT().DeleteSMTPRelayByTenant(mock.Anything, mock.Anything).
			Return(db.SmtpRelay{}, constraintError(constraintReferenced)).Once()

		assert.ErrorIs(t, newTestService(t, q, &fakeSecrets{}).Delete(t.Context(), t0, relayID), ErrReferenced)
	})
}

func TestDeleteSchedulesTheCredentialsForRemoval(t *testing.T) {
	t0 := workspace()
	relayID, path := uuid.New(), "tenants/old/resources/smtp-relays/x/versions/1"
	current := relayRow(t0.ID, relayID, path)
	q, fake := newMockQuerier(t), &fakeSecrets{}
	q.EXPECT().GetSMTPRelayByTenantForUpdate(mock.Anything, db.GetSMTPRelayByTenantForUpdateParams{ID: relayID, TenantID: t0.ID}).
		Return(current, nil).Once()
	q.EXPECT().DeleteSMTPRelayByTenant(mock.Anything, db.DeleteSMTPRelayByTenantParams{ID: relayID, TenantID: t0.ID}).
		Return(current, nil).Once()
	var enqueued []db.EnqueueSecretCleanupParams
	q.EXPECT().EnqueueSecretCleanup(mock.Anything, mock.AnythingOfType("db.EnqueueSecretCleanupParams")).
		Run(func(_ context.Context, arg db.EnqueueSecretCleanupParams) { enqueued = append(enqueued, arg) }).
		Return(nil).Once()

	require.NoError(t, newTestService(t, q, fake).Delete(t.Context(), t0, relayID))

	require.Len(t, enqueued, 1)
	assert.Equal(t, path, enqueued[0].VaultPath)
	assert.Equal(t, relayResourceKind, enqueued[0].ResourceKind)
	assert.WithinDuration(t, time.Now(), enqueued[0].AvailableAt, time.Minute)
	assert.Empty(t, fake.removed, "the cleaner removes the credentials, not the request")
}

func TestNotFoundMapping(t *testing.T) {
	t0 := workspace()
	relayID := uuid.New()

	t.Run("get", func(t *testing.T) {
		q := newMockQuerier(t)
		q.EXPECT().GetSMTPRelayByTenant(mock.Anything, mock.Anything).Return(db.SmtpRelay{}, pgx.ErrNoRows).Once()
		_, err := newTestService(t, q, &fakeSecrets{}).Get(t.Context(), t0, relayID)
		assert.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("get by reference names the reference", func(t *testing.T) {
		q := newMockQuerier(t)
		q.EXPECT().GetSMTPRelayByRef(mock.Anything, db.GetSMTPRelayByRefParams{TenantID: t0.ID, RelayRef: "provider-primary"}).
			Return(db.SmtpRelay{}, pgx.ErrNoRows).Once()
		_, err := newTestService(t, q, &fakeSecrets{}).GetByRef(t.Context(), t0, "provider-primary")
		assert.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("update", func(t *testing.T) {
		q := newMockQuerier(t)
		q.EXPECT().GetSMTPRelayByTenant(mock.Anything, mock.Anything).Return(db.SmtpRelay{}, pgx.ErrNoRows).Once()
		_, err := newTestService(t, q, &fakeSecrets{}).Update(t.Context(), t0, relayID, UpdateInput{
			DisplayName: "Primary relay", Host: "smtp.provider.example", Port: 587, Username: "u", Password: "p",
		})
		assert.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("set active", func(t *testing.T) {
		q := newMockQuerier(t)
		q.EXPECT().GetSMTPRelayByTenant(mock.Anything, mock.Anything).Return(db.SmtpRelay{}, pgx.ErrNoRows).Once()
		_, err := newTestService(t, q, &fakeSecrets{}).SetActive(t.Context(), t0, relayID, true)
		assert.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("delete", func(t *testing.T) {
		q := newMockQuerier(t)
		q.EXPECT().GetSMTPRelayByTenantForUpdate(mock.Anything, mock.Anything).Return(db.SmtpRelay{}, pgx.ErrNoRows).Once()
		assert.ErrorIs(t, newTestService(t, q, &fakeSecrets{}).Delete(t.Context(), t0, relayID), ErrNotFound)
	})
}

func TestListPagesForwardAndBackwardsByDisplayName(t *testing.T) {
	t0 := workspace()
	page, err := ParsePage(t0, 10, "")
	require.NoError(t, err)

	q := newMockQuerier(t)
	q.EXPECT().ListSMTPRelaysByTenant(mock.Anything, db.ListSMTPRelaysByTenantParams{
		TenantID: t0.ID, Limit: page.Limit(),
	}).Return(nil, nil).Once()
	rows, err := newTestService(t, q, &fakeSecrets{}).List(t.Context(), t0, page)
	require.NoError(t, err)
	assert.Empty(t, rows)

	back, err := ParsePage(t0, 10, "")
	require.NoError(t, err)
	back.Reverse = true
	reverse := newMockQuerier(t)
	reverse.EXPECT().ListSMTPRelaysByTenantReverse(mock.Anything, db.ListSMTPRelaysByTenantReverseParams{
		TenantID: t0.ID, Limit: back.Limit(),
	}).Return(nil, nil).Once()
	_, err = newTestService(t, reverse, &fakeSecrets{}).List(t.Context(), t0, back)
	require.NoError(t, err)
}

func TestListRejectsACursorThatIsNotTheListsOwn(t *testing.T) {
	t0 := workspace()
	page, err := ParsePage(t0, 10, "")
	require.NoError(t, err)
	page.Cursor = []string{"Primary relay", "not-a-uuid"}

	_, err = newTestService(t, newMockQuerier(t), &fakeSecrets{}).List(t.Context(), t0, page)

	assert.ErrorIs(t, err, api.ErrInvalidPageToken)
}
