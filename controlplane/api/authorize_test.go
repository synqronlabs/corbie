// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api_test

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

var epoch = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

// store is the sessions, workspaces, members, and tokens one test sees.
type store struct {
	sessions map[string]db.GetAuthSessionByTokenHashRow
	tenants  map[string]db.Tenant
	roles    map[uuid.UUID]string
	tokens   map[string]db.ApiToken
	touched  []uuid.UUID
}

func newStore() *store {
	return &store{sessions: map[string]db.GetAuthSessionByTokenHashRow{}, tenants: map[string]db.Tenant{}, roles: map[uuid.UUID]string{}, tokens: map[string]db.ApiToken{}}
}

func (s *store) CreateAuthSession(_ context.Context, arg db.CreateAuthSessionParams) (db.AuthSession, error) {
	row := db.AuthSession{ID: uuid.New(), TokenHash: arg.TokenHash, UserID: arg.UserID, IdentityID: arg.IdentityID, CreatedAt: epoch, LastSeenAt: epoch, ExpiresAt: arg.ExpiresAt}
	s.sessions[string(arg.TokenHash)] = db.GetAuthSessionByTokenHashRow{AuthSession: row, UserStatus: "active"}
	return row, nil
}

func (s *store) GetAuthSessionByTokenHash(_ context.Context, hash []byte) (db.GetAuthSessionByTokenHashRow, error) {
	row, ok := s.sessions[string(hash)]
	if !ok {
		return row, pgx.ErrNoRows
	}
	return row, nil
}

func (s *store) TouchAuthSession(_ context.Context, id uuid.UUID) error {
	s.touched = append(s.touched, id)
	return nil
}

func (s *store) RevokeAuthSession(_ context.Context, id uuid.UUID) error {
	for hash, row := range s.sessions {
		if row.AuthSession.ID == id {
			row.AuthSession.RevokedAt = pgtype.Timestamptz{Time: epoch, Valid: true}
			s.sessions[hash] = row
		}
	}
	return nil
}

func (s *store) GetTenantBySlug(_ context.Context, slug string) (db.Tenant, error) {
	t, ok := s.tenants[slug]
	if !ok {
		return t, pgx.ErrNoRows
	}
	return t, nil
}

func (s *store) GetMemberRole(_ context.Context, arg db.GetMemberRoleParams) (string, error) {
	role, ok := s.roles[arg.UserID]
	if !ok || s.tenants["acme"].ID != arg.TenantID {
		return "", pgx.ErrNoRows
	}
	return role, nil
}

func (s *store) GetAPITokenByHash(_ context.Context, hash []byte) (db.ApiToken, error) {
	t, ok := s.tokens[string(hash)]
	if !ok {
		return t, pgx.ErrNoRows
	}
	return t, nil
}

func (s *store) TouchAPIToken(_ context.Context, id uuid.UUID) error {
	s.touched = append(s.touched, id)
	return nil
}

type fixture struct {
	store    *store
	clock    *time.Time
	sessions *identity.Sessions
	auth     *api.Authorizer
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	now := epoch
	f := fixture{store: newStore(), clock: &now}
	var err error
	f.sessions, err = identity.NewSessions(f.store, nil, 0, 0, func() time.Time { return *f.clock })
	require.NoError(t, err)
	f.auth, err = api.NewAuthorizer(f.sessions, nil, f.store, slog.New(slog.DiscardHandler), func() time.Time { return *f.clock })
	require.NoError(t, err)
	f.store.tenants["acme"] = db.Tenant{ID: uuid.New(), Slug: "acme", Status: "active"}
	f.store.tenants["other"] = db.Tenant{ID: uuid.New(), Slug: "other", Status: "active"}
	return f
}

// session signs a user in, with a role in acme when role is not empty.
func (f fixture) session(t *testing.T, role string, admin bool) string {
	t.Helper()
	user := uuid.New()
	token, _, err := f.sessions.Create(context.Background(), user, uuid.New())
	require.NoError(t, err)
	row := f.store.sessions[string(identity.HashToken(token))]
	row.IsPlatformAdmin = admin
	f.store.sessions[string(identity.HashToken(token))] = row
	if role != "" {
		f.store.roles[user] = role
	}
	return token
}

// call authorizes operation on the workspace slug with token.
func (f fixture) call(operation gen.OperationName, slug, token string) (identity.Principal, error) {
	ctx := api.WithRoute(context.Background(), api.Route{PathValues: map[string]string{"slug": slug}, Matched: true})
	ctx, err := f.auth.HandleBearerAuth(ctx, operation, gen.BearerAuth{Token: token})
	if err != nil {
		return identity.Principal{}, err
	}
	p, _ := identity.FromContext(ctx)
	return p, nil
}

func TestHumansAreAuthorizedByKindMembershipAndScope(t *testing.T) {
	f := newFixture(t)
	owner := f.session(t, "owner", false)
	operator := f.session(t, "operator", false)
	outsider := f.session(t, "", false)
	admin := f.session(t, "", true)

	p, err := f.call(gen.GetMeOperation, "", outsider)
	require.NoError(t, err, "a user-bound operation needs only a session")
	assert.Equal(t, identity.Human, p.Kind)

	p, err = f.call(gen.CreateInviteOperation, "acme", owner)
	require.NoError(t, err)
	assert.Equal(t, identity.RoleOwner, p.Role)
	assert.Equal(t, f.store.tenants["acme"].ID, p.TenantID)

	_, err = f.call(gen.ListDomainsOperation, "acme", operator)
	require.NoError(t, err, "an operator configures mail")
	_, err = f.call(gen.CreateInviteOperation, "acme", operator)
	require.ErrorIs(t, err, identity.ErrForbidden, "an operator does not manage members")

	_, err = f.call(gen.ListDomainsOperation, "acme", outsider)
	require.ErrorIs(t, err, identity.ErrNoWorkspace, "a non-member is told the workspace does not exist")
	_, err = f.call(gen.ListDomainsOperation, "nowhere", owner)
	require.ErrorIs(t, err, identity.ErrNoWorkspace)
	_, err = f.call(gen.ListDomainsOperation, "acme", admin)
	require.ErrorIs(t, err, identity.ErrNoWorkspace, "a platform administrator is not a member")

	_, err = f.call(gen.ListTenantsOperation, "", owner)
	require.ErrorIs(t, err, identity.ErrForbidden, "a platform operation needs a platform administrator")
	p, err = f.call(gen.ListTenantsOperation, "", admin)
	require.NoError(t, err)
	assert.True(t, p.PlatformAdmin)

	_, err = f.call(gen.GetPlatformTenantOperation, "other", owner)
	require.ErrorIs(t, err, identity.ErrForbidden, "a member does not get the platform read")
	_, err = f.call(gen.GetPlatformTenantOperation, "other", admin)
	require.NoError(t, err, "a platform administrator reads any workspace")

	_, err = f.call(gen.GetMeOperation, "", "not-a-token")
	require.ErrorIs(t, err, identity.ErrUnauthenticated)
	_, err = f.call(gen.GetMeOperation, "", "cbs_unknown")
	require.ErrorIs(t, err, identity.ErrUnauthenticated)
}

func TestAPITokensActOnlyInTheirWorkspaceWithinTheirScopes(t *testing.T) {
	f := newFixture(t)
	issue := func(tenant string, scopes []string, change func(*db.ApiToken)) string {
		token, hash, err := identity.NewToken(identity.PrefixAPIToken)
		require.NoError(t, err)
		row := db.ApiToken{ID: uuid.New(), TenantID: f.store.tenants[tenant].ID, TokenHash: hash, Scopes: scopes}
		if change != nil {
			change(&row)
		}
		f.store.tokens[string(hash)] = row
		return token
	}
	reader := issue("acme", []string{"domains.read"}, nil)
	p, err := f.call(gen.ListDomainsOperation, "acme", reader)
	require.NoError(t, err)
	assert.Equal(t, identity.Machine, p.Kind)
	assert.Contains(t, f.store.touched, p.TokenID, "a use is recorded")

	_, err = f.call(gen.ListDomainsOperation, "other", reader)
	require.ErrorIs(t, err, identity.ErrNoWorkspace, "a token never reaches another workspace")
	_, err = f.call(gen.CreateAPITokenOperation, "acme", reader)
	require.ErrorIs(t, err, identity.ErrForbidden, "a token acts only within its scopes")
	_, err = f.call(gen.GetMeOperation, "", reader)
	require.ErrorIs(t, err, identity.ErrForbidden, "a token is not a person")
	_, err = f.call(gen.ListTenantsOperation, "", issue("acme", []string{identity.PlatformAdminScope}, nil))
	require.ErrorIs(t, err, identity.ErrForbidden, "a token is never a platform administrator")

	revoked := issue("acme", []string{"domains.read"}, func(r *db.ApiToken) { r.RevokedAt = pgtype.Timestamptz{Time: epoch, Valid: true} })
	_, err = f.call(gen.ListDomainsOperation, "acme", revoked)
	require.ErrorIs(t, err, identity.ErrUnauthenticated)
	expired := issue("acme", []string{"domains.read"}, func(r *db.ApiToken) { r.ExpiresAt = pgtype.Timestamptz{Time: epoch, Valid: true} })
	_, err = f.call(gen.ListDomainsOperation, "acme", expired)
	require.ErrorIs(t, err, identity.ErrUnauthenticated, "a token expires at its expiry")
}

func TestEveryOperationNameMapsToItsPolicy(t *testing.T) {
	handler := reflect.TypeFor[gen.Handler]()
	for i := range handler.NumMethod() {
		name := handler.Method(i).Name
		if name == "NewError" {
			continue
		}
		_, ok := gen.OperationPolicies[api.OperationID(name)]
		assert.True(t, ok, "%s maps to no operationId", name)
	}
}

func TestRolesCoverTheContract(t *testing.T) {
	owner := identity.Scopes(identity.RoleOwner)
	used := map[string]bool{}
	for id, policy := range gen.OperationPolicies {
		for _, scope := range policy.Scopes {
			used[scope] = true
			if policy.TenantBound {
				assert.Contains(t, owner, scope, "an owner cannot call %s", id)
			}
		}
	}
	for _, role := range []identity.Role{identity.RoleOwner, identity.RoleAdmin, identity.RoleOperator} {
		for _, scope := range identity.Scopes(role) {
			assert.True(t, used[scope], "%s grants %s, which no operation requires", role, scope)
		}
	}
	assert.Equal(t, owner, identity.Scopes(identity.RoleAdmin), "owner-only actions are checked by role, not scope")
	operator := identity.Scopes(identity.RoleOperator)
	for _, scope := range []string{"members.write", "api_tokens.write", "tenant.write", "credentials.write"} {
		assert.False(t, slices.Contains(operator, scope), "an operator has %s", scope)
	}
	assert.Empty(t, identity.Scopes("auditor"))
}

// appAuthStore is the app-token rows one test sees.
type appAuthStore struct {
	row  db.GetAppTokenRow
	role string
}

func (s *appAuthStore) GetAppToken(context.Context, uuid.UUID) (db.GetAppTokenRow, error) {
	return s.row, nil
}

func (s *appAuthStore) GetMemberRole(context.Context, db.GetMemberRoleParams) (string, error) {
	if s.role == "" {
		return "", pgx.ErrNoRows
	}
	return s.role, nil
}

func (s *appAuthStore) TouchAppToken(context.Context, uuid.UUID) error { return nil }
func (s *appAuthStore) TouchInstallation(context.Context, uuid.UUID) error {
	return nil
}

type plainDecrypter string

func (d plainDecrypter) Decrypt(string) (string, error) { return string(d), nil }

func TestAppTokensActOnlyInTheirInstallationWithinTheIntersection(t *testing.T) {
	f := newFixture(t)
	tokenID, installationID := uuid.New(), uuid.New()
	apps, err := identity.NewAppTokens(&appAuthStore{
		row: db.GetAppTokenRow{
			AppToken: db.AppToken{ID: tokenID, ExpiresAt: epoch.Add(time.Hour)},
			AppInstallation: db.AppInstallation{
				ID: installationID, TenantID: f.store.tenants["acme"].ID, Status: "active",
				ApprovedBy: uuid.New(), GrantedScopes: []string{"domains.read", "tenant.read"},
			},
			ClientStatus: "active",
		},
		role: "operator",
	}, plainDecrypter(tokenID.String()+":"+installationID.String()), func() time.Time { return epoch })
	require.NoError(t, err)
	f.auth, err = api.NewAuthorizer(f.sessions, apps, f.store, slog.New(slog.DiscardHandler), func() time.Time { return epoch })
	require.NoError(t, err)

	p, err := f.call(gen.ListDomainsOperation, "acme", "opaque-app-token")
	require.NoError(t, err)
	assert.Equal(t, identity.App, p.Kind)
	assert.Equal(t, installationID, p.InstallationID)

	_, err = f.call(gen.ListDomainsOperation, "other", "opaque-app-token")
	require.ErrorIs(t, err, identity.ErrNoWorkspace, "an installation acts in one workspace")
	_, err = f.call(gen.CreateAPITokenOperation, "acme", "opaque-app-token")
	require.ErrorIs(t, err, identity.ErrForbidden, "an app acts only within its granted scopes")
	_, err = f.call(gen.GetMeOperation, "", "opaque-app-token")
	require.ErrorIs(t, err, identity.ErrUnauthenticated, "an app is not a person")
}
