// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package apitoken_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/apitoken"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

func TestIntegrationTokensAreScopedShownOnceAndRevocable(t *testing.T) {
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	svc, err := apitoken.NewService(apitoken.Options{Store: q, Tx: tx, Now: func() time.Time { return now }})
	require.NoError(t, err)
	acmeRow, err := q.CreateTenant(ctx, "acme")
	require.NoError(t, err)
	otherRow, err := q.CreateTenant(ctx, "other")
	require.NoError(t, err)
	acme := tenant.Tenant{ID: acmeRow.ID, Slug: "acme", State: tenant.Active}
	other := tenant.Tenant{ID: otherRow.ID, Slug: "other", State: tenant.Active}
	user, err := q.CreateUser(ctx, db.CreateUserParams{DisplayName: "Ada"})
	require.NoError(t, err)
	operator := identity.Principal{Kind: identity.Human, UserID: user.ID, TenantID: acme.ID, Role: identity.RoleOperator, Scopes: identity.Scopes(identity.RoleOperator)}

	token, row, err := svc.Create(ctx, acme, operator, apitoken.Request{Name: " ci ", Scopes: []string{"domains.read", "domains.read", "listeners.read"}})
	require.NoError(t, err)
	assert.True(t, identity.HasPrefix(token, identity.PrefixAPIToken))
	assert.Equal(t, "ci", row.Name)
	assert.Equal(t, []string{"domains.read", "listeners.read"}, row.Scopes)
	assert.Equal(t, identity.HashToken(token), row.TokenHash, "only the hash is stored")
	assert.Equal(t, user.ID, *row.CreatedBy)
	stored, err := q.GetAPITokenByHash(ctx, identity.HashToken(token))
	require.NoError(t, err)
	assert.Equal(t, row.ID, stored.ID)

	var invalid *api.ValidationError
	_, _, err = svc.Create(ctx, acme, operator, apitoken.Request{Name: "escalate", Scopes: []string{"members.write"}})
	require.ErrorAs(t, err, &invalid, "a token never grants more than its creator has")
	_, _, err = svc.Create(ctx, acme, operator, apitoken.Request{Name: "admin", Scopes: []string{identity.PlatformAdminScope}})
	require.ErrorAs(t, err, &invalid)
	past := now.Add(-time.Minute)
	_, _, err = svc.Create(ctx, acme, operator, apitoken.Request{Name: "old", Scopes: []string{"domains.read"}, ExpiresAt: &past})
	require.ErrorAs(t, err, &invalid)
	_, _, err = svc.Create(ctx, acme, operator, apitoken.Request{Name: " ", Scopes: []string{"domains.read"}})
	require.ErrorAs(t, err, &invalid)

	require.ErrorIs(t, svc.Revoke(ctx, other, operator, row.ID), apitoken.ErrNotFound, "another workspace cannot revoke it")
	require.NoError(t, svc.Revoke(ctx, acme, operator, row.ID))
	require.ErrorIs(t, svc.Revoke(ctx, acme, operator, row.ID), apitoken.ErrNotFound)

	page, err := api.ParsePage(10, "", "api-tokens", 2, false)
	require.NoError(t, err)
	listed, err := svc.List(ctx, acme, page)
	require.NoError(t, err)
	assert.Empty(t, listed, "a revoked token is not listed")
}
