// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package identity_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	now := epoch
	f := fixture{store: newStore(), clock: &now}
	var err error
	f.sessions, err = identity.NewSessions(f.store, nil, 0, 0, func() time.Time { return *f.clock })
	require.NoError(t, err)
	f.store.tenants["acme"] = db.Tenant{ID: uuid.New(), Slug: "acme", Status: "active"}
	f.store.tenants["other"] = db.Tenant{ID: uuid.New(), Slug: "other", Status: "active"}
	return f
}

// session signs a user in.
func (f fixture) session(t *testing.T) (string, uuid.UUID) {
	t.Helper()
	user := uuid.New()
	token, _, err := f.sessions.Create(context.Background(), user, uuid.New())
	require.NoError(t, err)
	return token, user
}

func TestTokensArePrefixedRandomAndStoredAsHashes(t *testing.T) {
	a, hashA, err := identity.NewToken(identity.PrefixSession)
	require.NoError(t, err)
	b, _, err := identity.NewToken(identity.PrefixSession)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(a, "cbs_"))
	assert.NotEqual(t, a, b)
	assert.Equal(t, hashA, identity.HashToken(a))
	assert.Len(t, hashA, 32)
	assert.NotContains(t, string(hashA), a)
}

func TestSessionsEndWhenExpiredIdleRevokedOrDisabled(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	token, user := f.session(t)
	got, err := f.sessions.Authenticate(ctx, token)
	require.NoError(t, err)
	assert.Equal(t, user, got.UserID)

	*f.clock = epoch.Add(7*24*time.Hour - time.Second)
	_, err = f.sessions.Authenticate(ctx, token)
	require.NoError(t, err, "a session used within the idle timeout continues")

	*f.clock = epoch.Add(7 * 24 * time.Hour)
	_, err = f.sessions.Authenticate(ctx, token)
	require.ErrorIs(t, err, identity.ErrUnauthenticated, "the fake store does not move last_seen_at, so the session is idle")

	*f.clock = epoch
	fresh, _ := f.session(t)
	row := f.store.sessions[string(identity.HashToken(fresh))]
	row.AuthSession.LastSeenAt = epoch.Add(30*24*time.Hour - time.Minute)
	f.store.sessions[string(identity.HashToken(fresh))] = row
	*f.clock = epoch.Add(30 * 24 * time.Hour)
	_, err = f.sessions.Authenticate(ctx, fresh)
	require.ErrorIs(t, err, identity.ErrUnauthenticated, "the absolute lifetime ends a session in use")

	*f.clock = epoch
	revoked, _ := f.session(t)
	session, err := f.sessions.Authenticate(ctx, revoked)
	require.NoError(t, err)
	require.NoError(t, f.sessions.Revoke(ctx, session.ID))
	_, err = f.sessions.Authenticate(ctx, revoked)
	require.ErrorIs(t, err, identity.ErrUnauthenticated)

	disabled, _ := f.session(t)
	row = f.store.sessions[string(identity.HashToken(disabled))]
	row.UserStatus = "disabled"
	f.store.sessions[string(identity.HashToken(disabled))] = row
	_, err = f.sessions.Authenticate(ctx, disabled)
	require.ErrorIs(t, err, identity.ErrUnauthenticated)

	_, err = f.sessions.Authenticate(ctx, "cbt_"+strings.TrimPrefix(token, "cbs_"))
	require.ErrorIs(t, err, identity.ErrUnauthenticated, "another kind of token is not a session")
}

func TestNewSessionsRefusesAnIdleTimeoutPastTheLifetime(t *testing.T) {
	_, err := identity.NewSessions(newStore(), nil, time.Hour, 2*time.Hour, nil)
	require.Error(t, err)
}
