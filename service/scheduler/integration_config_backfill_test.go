// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

type fakeIntegrationConfigStore struct {
	relays   []db.ListSMTPRelaysMissingConfigRow
	storage  []db.ListStorageIntegrationsMissingConfigRow
	relayFor []db.BackfillSMTPRelayConfigParams
	storeFor []db.BackfillStorageIntegrationConfigParams
}

func (f *fakeIntegrationConfigStore) ListSMTPRelaysMissingConfig(context.Context, int32) ([]db.ListSMTPRelaysMissingConfigRow, error) {
	return f.relays, nil
}

func (f *fakeIntegrationConfigStore) BackfillSMTPRelayConfig(_ context.Context, arg db.BackfillSMTPRelayConfigParams) (int64, error) {
	f.relayFor = append(f.relayFor, arg)
	return 1, nil
}

func (f *fakeIntegrationConfigStore) ListStorageIntegrationsMissingConfig(context.Context, int32) ([]db.ListStorageIntegrationsMissingConfigRow, error) {
	return f.storage, nil
}

func (f *fakeIntegrationConfigStore) BackfillStorageIntegrationConfig(_ context.Context, arg db.BackfillStorageIntegrationConfigParams) (int64, error) {
	f.storeFor = append(f.storeFor, arg)
	return 1, nil
}

type fakeIntegrationSecrets struct {
	relays  map[string]secrets.SMTPRelaySecret
	storage map[string]secrets.StorageIntegrationSecret
}

func (f fakeIntegrationSecrets) GetSMTPRelay(_ context.Context, _ uuid.UUID, ref string) (secrets.SMTPRelaySecret, error) {
	secret, ok := f.relays[ref]
	if !ok {
		return secrets.SMTPRelaySecret{}, errors.New("secret not found")
	}
	return secret, nil
}

func (f fakeIntegrationSecrets) GetStorageIntegration(_ context.Context, _ uuid.UUID, ref string) (secrets.StorageIntegrationSecret, error) {
	secret, ok := f.storage[ref]
	if !ok {
		return secrets.StorageIntegrationSecret{}, errors.New("secret not found")
	}
	return secret, nil
}

// TestIntegrationConfigBackfillCopiesWhatOpenBaoHolds checks that each row is filled from the
// version it points at, only with lengths of the credentials, and that an unreadable secret is
// skipped without stopping the rest.
func TestIntegrationConfigBackfillCopiesWhatOpenBaoHolds(t *testing.T) {
	tenantID := uuid.New()
	relayID, missingID, storageID := uuid.New(), uuid.New(), uuid.New()
	store := &fakeIntegrationConfigStore{
		relays: []db.ListSMTPRelaysMissingConfigRow{
			{ID: missingID, TenantID: tenantID, VaultPath: "gone"},
			{ID: relayID, TenantID: tenantID, VaultPath: "relay#v=2"},
		},
		storage: []db.ListStorageIntegrationsMissingConfigRow{{ID: storageID, TenantID: tenantID, VaultPath: "storage#v=1"}},
	}
	reader := fakeIntegrationSecrets{
		relays: map[string]secrets.SMTPRelaySecret{
			"relay#v=2": {Host: "smtp.example.com", Port: 587, Username: "user", Password: "pässword"},
		},
		storage: map[string]secrets.StorageIntegrationSecret{
			"storage#v=1": {AccessKey: "AKIA", SecretKey: "secret", BucketName: "b", Region: "r", EndpointURL: "https://s3", ForcePathStyle: true},
		},
	}

	err := newIntegrationConfigBackfillDriver(slog.New(slog.DiscardHandler), store, reader).Scan(t.Context(), nil)

	require.NoError(t, err)
	assert.Equal(t, []db.BackfillSMTPRelayConfigParams{{
		Host: "smtp.example.com", Port: 587, Username: "user", PasswordLength: 8,
		ID: relayID, TenantID: tenantID, VaultPath: "relay#v=2",
	}}, store.relayFor, "the unreadable relay is left for the next scan")
	assert.Equal(t, []db.BackfillStorageIntegrationConfigParams{{
		BucketName: "b", Region: "r", EndpointUrl: "https://s3", ForcePathStyle: true, AccessKey: "AKIA",
		SecretKeyLength: 6, ID: storageID, TenantID: tenantID, VaultPath: "storage#v=1",
	}}, store.storeFor)
}
