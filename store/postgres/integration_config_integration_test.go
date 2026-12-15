// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package postgres_test

import (
	"context"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

// TestIntegrationRelayConfigIsStoredAsWrittenAndBackfilledOnce covers the configuration columns: a
// create stores them byte for byte, the backfill finds only rows without them, and it fills a row
// only while the row still points at the secret version it read.
func TestIntegrationRelayConfigIsStoredAsWrittenAndBackfilledOnce(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	var tenantID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO tenants (slug) VALUES ('relays') RETURNING id`).Scan(&tenantID))

	created, err := q.CreateSMTPRelay(ctx, db.CreateSMTPRelayParams{
		ID: uuid.New(), TenantID: tenantID, RelayRef: "new", DisplayName: "New", VaultPath: "v1",
		Host: " SMTP.Example.com ", Port: 2525, Username: " user ", PasswordLength: 12,
	})
	require.NoError(t, err)
	assert.Equal(t, " SMTP.Example.com ", *created.Host)
	assert.Equal(t, " user ", *created.Username)
	assert.Equal(t, "v1", *created.ConfigVaultPath, "the configuration records the credentials it was written with")
	ready, err := q.MarkSMTPRelaySecretReady(ctx, db.MarkSMTPRelaySecretReadyParams{VaultPath: "v1#v=1", ID: created.ID, TenantID: tenantID})
	require.NoError(t, err)
	assert.Equal(t, "v1#v=1", *ready.ConfigVaultPath, "it moves with the staged credentials to the stored ones")

	var legacy uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO smtp_relays (tenant_id, relay_ref, display_name, vault_path)
		VALUES ($1, 'legacy', 'Legacy', 'v7') RETURNING id`, tenantID).Scan(&legacy))

	missing, err := q.ListSMTPRelaysMissingConfig(ctx, db.ListSMTPRelaysMissingConfigParams{AfterID: uuid.Nil(), Limit: 10})
	require.NoError(t, err)
	require.Len(t, missing, 1, "a relay created with its configuration is never backfilled")
	assert.Equal(t, legacy, missing[0].ID)

	fill := db.BackfillSMTPRelayConfigParams{
		Host: "smtp.example.com", Port: 587, Username: "u", PasswordLength: 4, ID: legacy, TenantID: tenantID, VaultPath: "v6",
	}
	filled, err := q.BackfillSMTPRelayConfig(ctx, fill)
	require.NoError(t, err)
	assert.Zero(t, filled, "a row that moved to another version is left for the next scan")

	fill.VaultPath = "v7"
	filled, err = q.BackfillSMTPRelayConfig(ctx, fill)
	require.NoError(t, err)
	assert.EqualValues(t, 1, filled)
	filled, err = q.BackfillSMTPRelayConfig(ctx, fill)
	require.NoError(t, err)
	assert.Zero(t, filled, "a filled row is not written again")

	_, err = pool.Exec(ctx, `UPDATE smtp_relays SET username = NULL WHERE id = $1`, legacy)
	assert.Error(t, err, "the configuration is set together or not at all")
	_, err = pool.Exec(ctx, `UPDATE smtp_relays SET port = NULL WHERE id = $1`, legacy)
	assert.Error(t, err, "a NULL port is not a complete configuration")

	// An older image moves the row to new credentials without writing their configuration.
	_, err = pool.Exec(ctx, `UPDATE smtp_relays SET vault_path = 'v8' WHERE id = $1`, legacy)
	require.NoError(t, err)
	missing, err = q.ListSMTPRelaysMissingConfig(ctx, db.ListSMTPRelaysMissingConfigParams{AfterID: uuid.Nil(), Limit: 10})
	require.NoError(t, err)
	require.Len(t, missing, 1, "configuration of replaced credentials is backfilled again")
	assert.Equal(t, "v8", missing[0].VaultPath)
	missing, err = q.ListSMTPRelaysMissingConfig(ctx, db.ListSMTPRelaysMissingConfigParams{AfterID: legacy, Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, missing, "the backfill pages past the rows it has seen")
}

func TestIntegrationStorageConfigIsStoredAsWrittenAndBackfilledOnce(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	var tenantID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO tenants (slug) VALUES ('storage') RETURNING id`).Scan(&tenantID))

	created, err := q.CreateStorageIntegration(ctx, db.CreateStorageIntegrationParams{
		ID: uuid.New(), TenantID: tenantID, StorageRef: "new", DisplayName: "New", VaultPath: "v1",
		BucketName: " b ", Region: " r ", EndpointUrl: "https://s3.example.com/", ForcePathStyle: true,
		AccessKey: "AKIA", SecretKeyLength: 40,
	})
	require.NoError(t, err)
	assert.Equal(t, "https://s3.example.com/", *created.EndpointUrl)

	var legacy uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO storage_integrations (tenant_id, storage_ref, display_name, vault_path)
		VALUES ($1, 'legacy', 'Legacy', 'v7') RETURNING id`, tenantID).Scan(&legacy))

	missing, err := q.ListStorageIntegrationsMissingConfig(ctx, db.ListStorageIntegrationsMissingConfigParams{AfterID: uuid.Nil(), Limit: 10})
	require.NoError(t, err)
	require.Len(t, missing, 1)
	assert.Equal(t, legacy, missing[0].ID)

	filled, err := q.BackfillStorageIntegrationConfig(ctx, db.BackfillStorageIntegrationConfigParams{
		BucketName: "b", Region: "r", AccessKey: "AKIA", SecretKeyLength: 40, ID: legacy, TenantID: tenantID, VaultPath: "v7",
	})
	require.NoError(t, err)
	assert.EqualValues(t, 1, filled)
	missing, err = q.ListStorageIntegrationsMissingConfig(ctx, db.ListStorageIntegrationsMissingConfigParams{AfterID: uuid.Nil(), Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, missing)
	_, err = pool.Exec(ctx, `UPDATE storage_integrations SET secret_key_length = NULL WHERE id = $1`, legacy)
	assert.Error(t, err, "a NULL secret key length is not a complete configuration")
}
