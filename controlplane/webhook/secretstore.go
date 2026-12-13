// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"time"

	"uuid"

	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// The secret_cleanup_jobs resource kinds an endpoint's OpenBao entries are queued under.
const (
	kindSigningSecret = "webhook_endpoint"
	kindCredential    = "webhook_endpoint_credential"
)

// stagedSecretCleanupDelay is how long an OpenBao entry a request is about to point at is kept
// before the cleanup sweep may delete it, so a request that fails between the write and the commit
// still has its previous entry. The entry the endpoint no longer names is queued immediately.
const stagedSecretCleanupDelay = 15 * time.Minute

// SecretStore keeps an endpoint's signing secret and its third-party credential in OpenBao.
// *secrets.VaultTenantResourceSecretStore implements it.
type SecretStore interface {
	PutWebhookEndpoint(ctx context.Context, tenantID uuid.UUID, webhookRef string, secret secrets.WebhookEndpointSecret) (string, error)
	PutWebhookEndpointCredential(ctx context.Context, tenantID uuid.UUID, path, value string) (string, error)
	DeletePath(ctx context.Context, secretRef string) error
}

// signingVersionPath is where one version of an endpoint's signing secret is written. Every write
// uses a fresh version path, so a rotation never overwrites the secret a receiver still verifies
// with and an interrupted write cannot corrupt the live one.
func signingVersionPath(tenantID, endpointID, versionID uuid.UUID) string {
	return "tenants/" + tenantID.String() + "/resources/webhook-endpoints/" + endpointID.String() +
		"/versions/" + versionID.String()
}

// credentialVersionPath is where one version of an endpoint's third-party credential is written. It
// is kept apart from the signing secret so rotating one never rewrites the other.
func credentialVersionPath(tenantID, endpointID, versionID uuid.UUID) string {
	return "tenants/" + tenantID.String() + "/resources/webhook-endpoints/" + endpointID.String() +
		"/credentials/" + versionID.String()
}

// cleanupQueue accepts a secret cleanup job: *db.Queries and the transaction's db.Querier both
// implement it, so a job is queued inside the write that depends on it or beside it.
type cleanupQueue interface {
	EnqueueSecretCleanup(ctx context.Context, arg db.EnqueueSecretCleanupParams) error
}

// enqueueCleanup queues a Vault entry for deletion at availableAt.
func enqueueCleanup(ctx context.Context, q cleanupQueue, path, kind string, availableAt time.Time) error {
	return q.EnqueueSecretCleanup(ctx, db.EnqueueSecretCleanupParams{
		VaultPath: path, ResourceKind: kind, AvailableAt: availableAt.UTC(),
	})
}
