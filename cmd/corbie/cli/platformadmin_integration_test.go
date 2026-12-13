// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package cli

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

// TestIntegrationPlatformAdminIsAudited proves the operator command's write:
// the flag and its audit row commit together, and a revoke records its own
// event.
func TestIntegrationPlatformAdminIsAudited(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	queries := db.New(pool)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	user, err := queries.CreateUser(ctx, db.CreateUserParams{DisplayName: "Operator"})
	require.NoError(t, err)

	granted, err := setPlatformAdmin(ctx, tx, user.ID, true)
	require.NoError(t, err)
	assert.True(t, granted.IsPlatformAdmin)

	var actorKind, action, status string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT actor_kind, action, status FROM audit_log WHERE resource_id = $1 ORDER BY created_at`,
		user.ID.String()).Scan(&actorKind, &action, &status))
	assert.Equal(t, "system", actorKind)
	assert.Equal(t, "platform_admin.granted", action)
	assert.Equal(t, "success", status)

	revoked, err := setPlatformAdmin(ctx, tx, user.ID, false)
	require.NoError(t, err)
	assert.False(t, revoked.IsPlatformAdmin)

	var count int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM audit_log WHERE resource_id = $1`, user.ID.String()).Scan(&count))
	assert.Equal(t, 2, count, "a revoke records its own event")
}
