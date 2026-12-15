// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// TestConfigReadsTheRowWithoutOpenBao is the list path: a row that keeps its configuration is
// answered from Postgres alone.
func TestConfigReadsTheRowWithoutOpenBao(t *testing.T) {
	fake := &fakeSecrets{}
	row := withConfig(db.StorageIntegration{ID: uuid.New(), TenantID: uuid.New()}, db.CreateStorageIntegrationParams{
		BucketName: " bucket", Region: "eu-west-1", EndpointUrl: "https://s3.example.com/", ForcePathStyle: true,
		AccessKey: "AKIA", SecretKeyLength: 40,
	})

	config, err := newTestService(t, newFakeStore(), fake).Config(t.Context(), row)

	require.NoError(t, err)
	assert.Equal(t, Config{
		BucketName: " bucket", Region: "eu-west-1", EndpointURL: "https://s3.example.com/", ForcePathStyle: true,
		AccessKey: "AKIA", SecretKeyLength: 40,
	}, config)
	assert.Zero(t, fake.reads, "a stored configuration never reaches OpenBao")
}

// TestConfigFallsBackToOpenBaoBeforeTheBackfill covers an integration created before rows kept
// their configuration.
func TestConfigFallsBackToOpenBaoBeforeTheBackfill(t *testing.T) {
	fake := &fakeSecrets{stored: secrets.StorageIntegrationSecret{
		AccessKey: "AKIA", SecretKey: "s3cret", BucketName: "bucket", Region: "us-east-1",
	}}

	config, err := newTestService(t, newFakeStore(), fake).Config(t.Context(), db.StorageIntegration{ID: uuid.New(), VaultPath: "p"})

	require.NoError(t, err)
	assert.Equal(t, Config{BucketName: "bucket", Region: "us-east-1", AccessKey: "AKIA", SecretKeyLength: 6}, config)
	assert.Equal(t, 1, fake.reads)
}

func TestConfigReportsAnUnreadableSecret(t *testing.T) {
	fake := &fakeSecrets{getErr: assert.AnError}

	_, err := newTestService(t, newFakeStore(), fake).Config(t.Context(), db.StorageIntegration{ID: uuid.New()})

	assert.ErrorIs(t, err, assert.AnError)
}
