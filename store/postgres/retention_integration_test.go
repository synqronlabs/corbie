// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

func TestIntegrationRetentionDeletesOnlyRowsPastTheirWindow(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	now := time.Now().UTC()
	cutoff := now.Add(-30 * 24 * time.Hour)
	before := cutoff.Add(-time.Hour)
	after := cutoff.Add(time.Hour)

	var tenantID, userID, identityID, installationID, appClientID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO tenants (slug) VALUES ('acme') RETURNING id`).Scan(&tenantID))
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO users (display_name) VALUES ('Ada') RETURNING id`).Scan(&userID))
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO user_identities (user_id, issuer, subject, provider_kind, email, email_verified) VALUES ($1, 'issuer', 'subject', 'oidc', 'ada@example.test', true) RETURNING id`, userID).Scan(&identityID))
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO app_clients (client_id, display_name, scopes) VALUES ('app_test', 'Test', ARRAY['connected_apps.write']) RETURNING id`).Scan(&appClientID))
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO app_installations (app_client_id, tenant_id, granted_scopes, approved_by) VALUES ($1, $2, ARRAY['connected_apps.write'], $3) RETURNING id`, appClientID, tenantID, userID).Scan(&installationID))
	hash := func() []byte { b := uuid.New(); return b[:] }
	session := func(expires time.Time, revoked *time.Time) {
		_, err := pool.Exec(ctx, `INSERT INTO auth_sessions (token_hash, user_id, identity_id, created_at, expires_at, revoked_at) VALUES ($1, $2, $3, $4, $5, $6)`, hash(), userID, identityID, expires.Add(-48*time.Hour), expires, revoked)
		require.NoError(t, err)
	}
	session(before, nil)                 // deleted: expired before the cutoff
	session(after, nil)                  // kept: still inside the retention window
	session(now.Add(time.Hour), &before) // deleted: revoked before the cutoff

	invite := func(status string, expires time.Time) {
		var accepted *time.Time
		if status == "accepted" {
			accepted = &before
		}
		_, err := pool.Exec(ctx, `INSERT INTO workspace_invites (tenant_id, role, email, status, created_at, expires_at, accepted_by, accepted_at, updated_at) VALUES ($1, 'operator', 'x@example.test', $2, $3, $4, $5, $6, $7)`, tenantID, status, expires.Add(-48*time.Hour), expires, userID, accepted, expires.Add(-time.Hour))
		require.NoError(t, err)
	}
	invite("pending", before)  // deleted: expired before the cutoff
	invite("pending", after)   // kept
	invite("accepted", before) // deleted: accepted before the cutoff
	invite("revoked", before)  // deleted: revoked before the cutoff

	token := func(expires *time.Time, revoked *time.Time) {
		_, err := pool.Exec(ctx, `INSERT INTO api_tokens (tenant_id, name, token_hash, scopes, created_at, expires_at, revoked_at) VALUES ($1, 'ci', $2, ARRAY['domains.read'], $3, $4, $5)`, tenantID, hash(), now.Add(-48*time.Hour), expires, revoked)
		require.NoError(t, err)
	}
	token(&before, nil) // deleted
	token(nil, &before) // deleted: revoked before the cutoff
	token(nil, nil)     // kept: no expiry and not revoked
	token(nil, nil)     // kept

	appToken := func(refreshExpires time.Time) {
		_, err := pool.Exec(ctx, `INSERT INTO app_tokens (installation_id, refresh_token_hash, created_at, expires_at, refresh_expires_at) VALUES ($1, $2, $3, $4, $5)`, installationID, hash(), refreshExpires.Add(-48*time.Hour), refreshExpires.Add(-time.Hour), refreshExpires)
		require.NoError(t, err)
	}
	appToken(before) // deleted
	appToken(after)  // kept

	device := func(expires time.Time) {
		_, err := pool.Exec(ctx, `INSERT INTO app_device_authorizations (app_client_id, device_code_hash, user_code_hash, requested_scopes, expires_at, created_at) VALUES ($1, $2, $3, ARRAY['connected_apps.write'], $4, $5)`, appClientID, hash(), hash(), expires, expires.Add(-time.Minute))
		require.NoError(t, err)
	}
	device(now.Add(-2 * 24 * time.Hour)) // deleted: expired more than a day ago
	device(now.Add(time.Hour))           // kept

	deleted, err := q.DeleteExpiredAuthSessions(ctx, cutoff)
	require.NoError(t, err)
	assert.Equal(t, int64(2), deleted)
	deleted, err = q.DeleteFinishedWorkspaceInvites(ctx, cutoff)
	require.NoError(t, err)
	assert.Equal(t, int64(3), deleted)
	deleted, err = q.DeleteFinishedAPITokens(ctx, pgtype.Timestamptz{Time: cutoff, Valid: true})
	require.NoError(t, err)
	assert.Equal(t, int64(2), deleted)
	deleted, err = q.DeleteFinishedAppTokens(ctx, cutoff)
	require.NoError(t, err)
	assert.Equal(t, int64(1), deleted)
	deleted, err = q.DeleteExpiredDeviceAuthorizations(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), deleted)

	var sessions, invites, tokens, appTokens, devices int
	for query, into := range map[string]*int{
		`SELECT count(*) FROM auth_sessions`:             &sessions,
		`SELECT count(*) FROM workspace_invites`:         &invites,
		`SELECT count(*) FROM api_tokens`:                &tokens,
		`SELECT count(*) FROM app_tokens`:                &appTokens,
		`SELECT count(*) FROM app_device_authorizations`: &devices,
	} {
		require.NoError(t, pool.QueryRow(ctx, query).Scan(into))
	}
	assert.Equal(t, 1, sessions)
	assert.Equal(t, 1, invites)
	assert.Equal(t, 2, tokens)
	assert.Equal(t, 1, appTokens)
	assert.Equal(t, 1, devices)
}
