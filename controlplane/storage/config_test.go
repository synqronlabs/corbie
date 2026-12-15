// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"

	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

func storedRow(path string) db.StorageIntegration {
	return storedWithConfig(db.StorageIntegration{ID: uuid.New(), TenantID: uuid.New(), VaultPath: path, SecretPresent: true}, db.CreateStorageIntegrationParams{
		BucketName: " bucket", Region: "eu-west-1", EndpointUrl: "https://s3.example.com/", ForcePathStyle: true,
		AccessKey: "AKIA", SecretKeyLength: 40,
	})
}

// TestConfigReadsTheRowWithoutOpenBao is the list path: a row that keeps its configuration is
// answered from Postgres alone.
func TestConfigReadsTheRowWithoutOpenBao(t *testing.T) {
	fake := &fakeSecrets{}

	config, ok := newTestService(t, newFakeStore(), fake).Config(t.Context(), storedRow("p"))

	assert.True(t, ok)
	assert.Equal(t, Config{
		BucketName: " bucket", Region: "eu-west-1", EndpointURL: "https://s3.example.com/", ForcePathStyle: true,
		AccessKey: "AKIA", SecretKeyLength: 40,
	}, config)
	assert.Zero(t, fake.reads, "a stored configuration never reaches OpenBao")
}

// TestConfigFallsBackToOpenBaoBeforeTheBackfill covers an integration created before rows kept
// their configuration. An endpoint stored with user information shows without it.
func TestConfigFallsBackToOpenBaoBeforeTheBackfill(t *testing.T) {
	fake := &fakeSecrets{stored: secrets.StorageIntegrationSecret{
		AccessKey: "AKIA", SecretKey: "s3cret", BucketName: "bucket", Region: "us-east-1",
		EndpointURL: "https://user:hunter2@s3.example.com",
	}}

	config, ok := newTestService(t, newFakeStore(), fake).Config(t.Context(), db.StorageIntegration{ID: uuid.New(), VaultPath: "p", SecretPresent: true})

	assert.True(t, ok)
	assert.Equal(t, Config{BucketName: "bucket", Region: "us-east-1", EndpointURL: "https://s3.example.com", AccessKey: "AKIA", SecretKeyLength: 6}, config)
	assert.Equal(t, 1, fake.reads)
}

// TestConfigIgnoresConfigurationOfReplacedCredentials covers an older image moving the row to new
// credentials without writing their configuration: the stale columns are not returned.
func TestConfigIgnoresConfigurationOfReplacedCredentials(t *testing.T) {
	fake := &fakeSecrets{stored: secrets.StorageIntegrationSecret{AccessKey: "AKIB", SecretKey: "other", BucketName: "next", Region: "us-east-1"}}
	row := storedRow("p#v=1")
	row.VaultPath = "p#v=2"

	config, ok := newTestService(t, newFakeStore(), fake).Config(t.Context(), row)

	assert.True(t, ok)
	assert.Equal(t, Config{BucketName: "next", Region: "us-east-1", AccessKey: "AKIB", SecretKeyLength: 5}, config)
	assert.Equal(t, 1, fake.reads)
}

// TestConfigIsUnavailableWithoutCredentials covers a row whose credentials were never stored: it
// has nothing in OpenBao, so nothing is read and the integration is returned without configuration.
func TestConfigIsUnavailableWithoutCredentials(t *testing.T) {
	fake := &fakeSecrets{getErr: assert.AnError}

	_, ok := newTestService(t, newFakeStore(), fake).Config(t.Context(), db.StorageIntegration{ID: uuid.New(), VaultPath: "staged"})

	assert.False(t, ok)
	assert.Zero(t, fake.reads)
}

func TestConfigIsUnavailableWhenTheSecretCannotBeRead(t *testing.T) {
	fake := &fakeSecrets{getErr: assert.AnError}

	_, ok := newTestService(t, newFakeStore(), fake).Config(t.Context(), db.StorageIntegration{ID: uuid.New(), SecretPresent: true})

	assert.False(t, ok)
}
