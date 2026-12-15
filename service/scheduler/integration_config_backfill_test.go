// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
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

// ListSMTPRelaysMissingConfig pages through relays in id order after the cursor, as the query does.
func (f *fakeIntegrationConfigStore) ListSMTPRelaysMissingConfig(_ context.Context, arg db.ListSMTPRelaysMissingConfigParams) ([]db.ListSMTPRelaysMissingConfigRow, error) {
	var page []db.ListSMTPRelaysMissingConfigRow
	for _, row := range f.relays {
		if row.ID.String() > arg.AfterID.String() && len(page) < int(arg.Limit) {
			page = append(page, row)
		}
	}
	return page, nil
}

func (f *fakeIntegrationConfigStore) BackfillSMTPRelayConfig(_ context.Context, arg db.BackfillSMTPRelayConfigParams) (int64, error) {
	f.relayFor = append(f.relayFor, arg)
	return 1, nil
}

func (f *fakeIntegrationConfigStore) ListStorageIntegrationsMissingConfig(_ context.Context, arg db.ListStorageIntegrationsMissingConfigParams) ([]db.ListStorageIntegrationsMissingConfigRow, error) {
	var page []db.ListStorageIntegrationsMissingConfigRow
	for _, row := range f.storage {
		if row.ID.String() > arg.AfterID.String() && len(page) < int(arg.Limit) {
			page = append(page, row)
		}
	}
	return page, nil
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
	relays := []db.ListSMTPRelaysMissingConfigRow{
		{ID: missingID, TenantID: tenantID, VaultPath: "gone"},
		{ID: relayID, TenantID: tenantID, VaultPath: "relay#v=2"},
	}
	slices.SortFunc(relays, func(a, b db.ListSMTPRelaysMissingConfigRow) int { return strings.Compare(a.ID.String(), b.ID.String()) })
	store := &fakeIntegrationConfigStore{
		relays:  relays,
		storage: []db.ListStorageIntegrationsMissingConfigRow{{ID: storageID, TenantID: tenantID, VaultPath: "storage#v=1"}},
	}
	reader := fakeIntegrationSecrets{
		relays: map[string]secrets.SMTPRelaySecret{
			"relay#v=2": {Host: "smtp.example.com", Port: 587, Username: "user", Password: "pässword"},
		},
		storage: map[string]secrets.StorageIntegrationSecret{
			// An endpoint stored before user information was refused is copied without it.
			"storage#v=1": {AccessKey: "AKIA", SecretKey: "secret", BucketName: "b", Region: "r", EndpointURL: "https://user:pw@s3", ForcePathStyle: true},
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

// TestIntegrationConfigBackfillGoesOnPastRowsItCannotFill checks that a full batch of unreadable
// secrets does not keep the backfill from the rows after it: each scan starts where the last one
// stopped, and a short batch starts the next pass from the beginning.
func TestIntegrationConfigBackfillGoesOnPastRowsItCannotFill(t *testing.T) {
	tenantID := uuid.New()
	rows := make([]db.ListSMTPRelaysMissingConfigRow, integrationConfigBackfillBatch+1)
	for i := range rows {
		rows[i] = db.ListSMTPRelaysMissingConfigRow{ID: uuid.New(), TenantID: tenantID, VaultPath: "unreadable"}
	}
	slices.SortFunc(rows, func(a, b db.ListSMTPRelaysMissingConfigRow) int { return strings.Compare(a.ID.String(), b.ID.String()) })
	last := &rows[len(rows)-1]
	last.VaultPath = "relay#v=1"
	store := &fakeIntegrationConfigStore{relays: rows}
	reader := fakeIntegrationSecrets{relays: map[string]secrets.SMTPRelaySecret{
		"relay#v=1": {Host: "smtp.example.com", Port: 587, Username: "user", Password: "pw"},
	}}
	driver := newIntegrationConfigBackfillDriver(slog.New(slog.DiscardHandler), store, reader)

	require.NoError(t, driver.Scan(t.Context(), nil))
	assert.Empty(t, store.relayFor, "the first batch is all unreadable")
	require.NoError(t, driver.Scan(t.Context(), nil))
	require.Len(t, store.relayFor, 1, "the next scan reaches the row after them")
	assert.Equal(t, last.ID, store.relayFor[0].ID)
	assert.Equal(t, uuid.Nil(), driver.relaysAfter, "a short batch ends the pass")
}
