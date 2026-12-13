// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"context"
	"time"

	"uuid"

	db "corbie.sh/store/postgres/gen"
)

// secretPath is the OpenBao path of one version of a relay's credentials. Each create and update
// draws a fresh version, so a write never overwrites credentials an edge agent may be holding a
// reference to.
func secretPath(tenantID, relayID, versionID uuid.UUID) string {
	return "tenants/" + tenantID.String() + "/resources/smtp-relays/" + relayID.String() +
		"/versions/" + versionID.String()
}

// cleanupQueue records a credentials path for the secret cleaner. *db.Queries implements it.
type cleanupQueue interface {
	EnqueueSecretCleanup(ctx context.Context, arg db.EnqueueSecretCleanupParams) error
}

// stageCleanup records a credentials path for removal after delay, so a write whose request dies
// before its row commits is still swept.
func stageCleanup(ctx context.Context, q cleanupQueue, path string, delay time.Duration) error {
	return q.EnqueueSecretCleanup(ctx, db.EnqueueSecretCleanupParams{
		VaultPath: path, ResourceKind: relayResourceKind, AvailableAt: time.Now().UTC().Add(delay),
	})
}

// cleanupNow records a credentials path for removal as soon as the cleaner next runs.
func cleanupNow(ctx context.Context, q cleanupQueue, path string) error {
	return q.EnqueueSecretCleanup(ctx, db.EnqueueSecretCleanupParams{
		VaultPath: path, ResourceKind: relayResourceKind, AvailableAt: time.Now().UTC(),
	})
}
