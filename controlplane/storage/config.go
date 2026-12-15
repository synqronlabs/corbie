// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"context"
	"fmt"
	"unicode/utf8"

	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// Config is a storage integration's bucket settings and access key ID as the client wrote them,
// and the length of its secret key. It is what the API returns; the archive worker connects with
// the secret in OpenBao, whose bucket, region, and endpoint are normalized.
type Config struct {
	BucketName      string
	Region          string
	EndpointURL     string
	ForcePathStyle  bool
	AccessKey       string
	SecretKeyLength int
}

// configOf is the configuration a create or an update stores, from the values as written.
func configOf(bucketName, region, endpointURL string, forcePathStyle bool, accessKey, secretKey string) Config {
	return Config{
		BucketName: bucketName, Region: region, EndpointURL: endpointURL, ForcePathStyle: forcePathStyle,
		AccessKey: accessKey, SecretKeyLength: utf8.RuneCountInString(secretKey),
	}
}

// storedConfig is the configuration the row keeps, and false for a row created before integrations
// kept it, until the scheduler's backfill fills it.
func storedConfig(row db.StorageIntegration) (Config, bool) {
	if row.BucketName == nil || row.Region == nil || row.EndpointUrl == nil || row.ForcePathStyle == nil ||
		row.AccessKey == nil || row.SecretKeyLength == nil {
		return Config{}, false
	}
	return Config{
		BucketName: *row.BucketName, Region: *row.Region, EndpointURL: *row.EndpointUrl,
		ForcePathStyle: *row.ForcePathStyle, AccessKey: *row.AccessKey, SecretKeyLength: int(*row.SecretKeyLength),
	}, true
}

// configFromSecret is the configuration of an integration that has none in its row: what OpenBao
// holds, which is the normalized form.
func configFromSecret(secret secrets.StorageIntegrationSecret) Config {
	return configOf(secret.BucketName, secret.Region, secret.EndpointURL, secret.ForcePathStyle, secret.AccessKey, secret.SecretKey)
}

// Config returns the integration's configuration: from its row, or from OpenBao for a row the
// backfill has not reached yet.
func (s *Service) Config(ctx context.Context, row db.StorageIntegration) (Config, error) {
	if config, ok := storedConfig(row); ok {
		return config, nil
	}
	secret, err := s.secrets.GetStorageIntegration(ctx, row.TenantID, row.VaultPath)
	if err != nil {
		return Config{}, fmt.Errorf("storage: read configuration: %w", err)
	}
	return configFromSecret(secret), nil
}
