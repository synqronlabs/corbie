// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package connectedapp_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zitadel/oidc/v3/pkg/oidc"
	"github.com/zitadel/oidc/v3/pkg/op"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/connectedapp"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

const (
	issuer       = "https://api.example.test"
	dashboardURL = "https://app.example.test"
	clientID     = "client-1"
)

type fixture struct {
	svc       *connectedapp.Service
	apps      *identity.AppTokens
	oauth     *connectedapp.OAuthHandler
	queries   *db.Queries
	workspace tenant.Tenant
	owner     identity.Principal
	pool      *pgxpool.Pool
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	ctx := context.Background()
	pool := testutil.NewPostgresPool(t)
	queries := db.New(pool)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)

	var key [32]byte
	for i := range key {
		key[i] = byte(i)
	}
	crypto := op.NewAES256GCMCrypto(key, "test")
	svc, err := connectedapp.NewService(connectedapp.Options{Store: queries, Tx: tx, Crypto: crypto})
	require.NoError(t, err)
	storage, err := connectedapp.NewStorage(queries, nil)
	require.NoError(t, err)
	provider, err := connectedapp.NewProvider(storage, connectedapp.ProviderConfig{
		Issuer: issuer, DashboardURL: dashboardURL, CryptoKey: key, CryptoKeyID: "test",
	})
	require.NoError(t, err)
	oauth, err := connectedapp.NewOAuthHandler(provider, svc, issuer, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	apps, err := identity.NewAppTokens(queries, crypto, nil)
	require.NoError(t, err)

	row, err := queries.CreateTenant(ctx, "acme")
	require.NoError(t, err)
	workspace := tenant.Tenant{ID: row.ID, Slug: row.Slug, State: tenant.Active}
	owner := newPerson(t, queries, "owner@example.com")
	_, err = queries.CreateMember(ctx, db.CreateMemberParams{TenantID: row.ID, UserID: owner.UserID, Role: string(identity.RoleOwner)})
	require.NoError(t, err)
	owner.Role = identity.RoleOwner

	_, err = svc.RegisterClient(ctx, clientID, "Acme exporter", "https://acme.example", []string{"tenant.read", "domains.read"})
	require.NoError(t, err)
	return fixture{svc: svc, apps: apps, oauth: oauth, queries: queries, workspace: workspace, owner: owner, pool: pool}
}

// newPerson signs a user in with a verified identity.
func newPerson(t *testing.T, queries *db.Queries, email string) identity.Principal {
	t.Helper()
	ctx := context.Background()
	user, err := queries.CreateUser(ctx, db.CreateUserParams{DisplayName: email})
	require.NoError(t, err)
	id, err := queries.CreateUserIdentity(ctx, db.CreateUserIdentityParams{
		UserID: user.ID, Issuer: "https://issuer.example", Subject: uuid.New().String(),
		ProviderKind: "oidc", Email: &email, EmailVerified: true,
	})
	require.NoError(t, err)
	return identity.Principal{Kind: identity.Human, UserID: user.ID, IdentityID: id.ID}
}

// startFlow asks the library's device authorization endpoint for a code.
func (f fixture) startFlow(t *testing.T) oidc.DeviceAuthorizationResponse {
	t.Helper()
	form := url.Values{
		"client_id": {clientID},
		"scope":     {"tenant.read domains.read offline_access"},
	}
	body := strings.NewReader(form.Encode())
	req := httptest.NewRequest(http.MethodPost, "/oauth/device_authorization", body).WithContext(t.Context())
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	f.oauth.DeviceAuthorization().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var response oidc.DeviceAuthorizationResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.NotEmpty(t, response.DeviceCode)
	require.NotEmpty(t, response.UserCode)
	assert.Equal(t, 600, response.ExpiresIn)
	return response
}

// approve installs the app through the consent operation.
func (f fixture) approve(t *testing.T, code string) {
	t.Helper()
	err := f.svc.Decide(context.Background(), f.owner, connectedapp.Decide{
		UserCode: code, TenantSlug: "acme", Approve: true,
		Scopes: []string{"tenant.read", "domains.read", "offline_access"},
	})
	require.NoError(t, err)
}

// exchange polls the token endpoint.
func (f fixture) exchange(t *testing.T, form url.Values) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	f.oauth.Token().ServeHTTP(rec, req)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	return rec.Code, body
}

func TestIntegrationDeviceFlowIssuesAndRefreshes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	flow := f.startFlow(t)

	// Polling before approval says so, and does not mint anything.
	status, body := f.exchange(t, url.Values{
		"grant_type": {string(oidc.GrantTypeDeviceCode)}, "client_id": {clientID}, "device_code": {flow.DeviceCode},
	})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "authorization_pending", body["error"])

	f.approve(t, flow.UserCode)
	status, body = f.exchange(t, url.Values{
		"grant_type": {string(oidc.GrantTypeDeviceCode)}, "client_id": {clientID}, "device_code": {flow.DeviceCode},
	})
	require.Equal(t, http.StatusOK, status, body)
	access, _ := body["access_token"].(string)
	refresh, _ := body["refresh_token"].(string)
	require.NotEmpty(t, access)
	require.True(t, identity.HasPrefix(refresh, identity.TokenPrefixAppRefresh))
	assert.ElementsMatch(t, []string{"tenant.read", "domains.read", "offline_access"}, strings.Fields(body["scope"].(string)))

	// The access token is a workspace principal: the member's scopes
	// intersected with the grant, never offline_access.
	p, err := f.apps.Authenticate(ctx, access)
	require.NoError(t, err)
	assert.Equal(t, identity.App, p.Kind)
	assert.Equal(t, f.workspace.ID, p.TenantID)
	assert.Contains(t, p.Scopes, "tenant.read")
	assert.Contains(t, p.Scopes, "domains.read")
	assert.NotContains(t, p.Scopes, "offline_access")

	// A device code issues one pair.
	status, body = f.exchange(t, url.Values{
		"grant_type": {string(oidc.GrantTypeDeviceCode)}, "client_id": {clientID}, "device_code": {flow.DeviceCode},
	})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_grant", body["error"])

	// Refresh rotates.
	status, body = f.exchange(t, url.Values{
		"grant_type": {string(oidc.GrantTypeRefreshToken)}, "client_id": {clientID}, "refresh_token": {refresh},
	})
	require.Equal(t, http.StatusOK, status, body)
	rotated, _ := body["refresh_token"].(string)
	rotatedAccess, _ := body["access_token"].(string)
	require.NotEmpty(t, rotated)
	assert.NotEqual(t, refresh, rotated)

	// Reusing the spent refresh token revokes the installation, and the token
	// that replaced it stops working too.
	status, body = f.exchange(t, url.Values{
		"grant_type": {string(oidc.GrantTypeRefreshToken)}, "client_id": {clientID}, "refresh_token": {refresh},
	})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_grant", body["error"])
	_, err = f.apps.Authenticate(ctx, rotatedAccess)
	require.ErrorIs(t, err, identity.ErrUnauthenticated)

	installations, err := f.svc.Installations(ctx, f.workspace)
	require.NoError(t, err)
	require.Len(t, installations, 1)
	assert.Equal(t, "revoked", installations[0].Status, "refresh-token reuse revokes the installation")
	assert.Equal(t, string(identity.RoleOwner), string(f.owner.Role))
}

func TestIntegrationMembershipRemovalEndsAppAccess(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	flow := f.startFlow(t)
	f.approve(t, flow.UserCode)

	status, body := f.exchange(t, url.Values{
		"grant_type": {string(oidc.GrantTypeDeviceCode)}, "client_id": {clientID}, "device_code": {flow.DeviceCode},
	})
	require.Equal(t, http.StatusOK, status, body)
	access, _ := body["access_token"].(string)
	_, err := f.apps.Authenticate(ctx, access)
	require.NoError(t, err)

	_, err = f.queries.DeleteMember(ctx, db.DeleteMemberParams{TenantID: f.workspace.ID, UserID: f.owner.UserID})
	require.NoError(t, err)
	_, err = f.apps.Authenticate(ctx, access)
	require.ErrorIs(t, err, identity.ErrUnauthenticated, "the installation borrows a membership that no longer exists")
}

func TestIntegrationRevokingAnInstallationEndsAppAccess(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	flow := f.startFlow(t)
	f.approve(t, flow.UserCode)
	status, body := f.exchange(t, url.Values{
		"grant_type": {string(oidc.GrantTypeDeviceCode)}, "client_id": {clientID}, "device_code": {flow.DeviceCode},
	})
	require.Equal(t, http.StatusOK, status, body)
	access, _ := body["access_token"].(string)

	installations, err := f.svc.Installations(ctx, f.workspace)
	require.NoError(t, err)
	require.Len(t, installations, 1)
	assert.Equal(t, "active", installations[0].Status)
	assert.Nil(t, installations[0].RevokedAt)
	require.NoError(t, f.svc.RevokeInstallation(ctx, f.workspace, f.owner, installations[0].ID))

	_, err = f.apps.Authenticate(ctx, access)
	require.ErrorIs(t, err, identity.ErrUnauthenticated)

	installations, err = f.svc.Installations(ctx, f.workspace)
	require.NoError(t, err)
	require.Len(t, installations, 1, "a revoked installation stays listed as history")
	assert.Equal(t, "revoked", installations[0].Status)
	require.NotNil(t, installations[0].RevokedAt)

	err = f.svc.RevokeInstallation(ctx, f.workspace, f.owner, installations[0].ID)
	require.ErrorIs(t, err, connectedapp.ErrAlreadyRevoked, "revoking twice is a conflict, not a missing installation")
	err = f.svc.RevokeInstallation(ctx, f.workspace, f.owner, uuid.New())
	require.ErrorIs(t, err, connectedapp.ErrNotFound)
	other, err := f.queries.CreateTenant(ctx, "other")
	require.NoError(t, err)
	otherWorkspace := tenant.Tenant{ID: other.ID, Slug: other.Slug, State: tenant.Active}
	err = f.svc.RevokeInstallation(ctx, otherWorkspace, f.owner, installations[0].ID)
	require.ErrorIs(t, err, connectedapp.ErrNotFound, "another workspace's revoked installation stays not found")

	var installed, revoked int
	require.NoError(t, f.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'app.install'`).Scan(&installed))
	require.NoError(t, f.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'app.revoke'`).Scan(&revoked))
	assert.Equal(t, 1, installed)
	assert.Equal(t, 1, revoked)
}

func TestIntegrationRevokingATokenEndsItsPair(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	flow := f.startFlow(t)
	f.approve(t, flow.UserCode)
	status, body := f.exchange(t, url.Values{
		"grant_type": {string(oidc.GrantTypeDeviceCode)}, "client_id": {clientID}, "device_code": {flow.DeviceCode},
	})
	require.Equal(t, http.StatusOK, status, body)
	access, _ := body["access_token"].(string)
	refresh, _ := body["refresh_token"].(string)

	form := url.Values{"token": {refresh}, "client_id": {clientID}}
	req := httptest.NewRequest(http.MethodPost, "/oauth/revoke", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	f.oauth.Revocation().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	_, err := f.apps.Authenticate(ctx, access)
	require.ErrorIs(t, err, identity.ErrUnauthenticated, "the revoked pair stops working on the next request")
	status, body = f.exchange(t, url.Values{
		"grant_type": {string(oidc.GrantTypeRefreshToken)}, "client_id": {clientID}, "refresh_token": {refresh},
	})
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "invalid_grant", body["error"])

	// An unknown token is not an error either way.
	form = url.Values{"token": {"unknown"}, "client_id": {clientID}}
	req = httptest.NewRequest(http.MethodPost, "/oauth/revoke", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	f.oauth.Revocation().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
}
