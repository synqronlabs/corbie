// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package connectedapp

import (
	"context"
	"errors"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zitadel/oidc/v3/pkg/op"

	"corbie.sh/identity"
	rootlimit "corbie.sh/ratelimit"
	db "corbie.sh/store/postgres/gen"
)

// verificationStore is a Store whose device-flow reads are fixed, so the cap can be tested
// without Postgres.
type verificationStore struct {
	Store
	row         db.GetDeviceAuthorizationByUserCodeRow
	memberships []db.ListMembershipsByUserRow
}

func (s *verificationStore) GetDeviceAuthorizationByUserCode(context.Context, []byte) (db.GetDeviceAuthorizationByUserCodeRow, error) {
	return s.row, nil
}

func (s *verificationStore) ListMembershipsByUser(context.Context, uuid.UUID) ([]db.ListMembershipsByUserRow, error) {
	return s.memberships, nil
}

func (s *verificationStore) DenyDeviceAuthorization(context.Context, uuid.UUID) (int64, error) {
	return 1, nil
}

// noTx is a transaction runner the verification path must not call.
type noTx struct{}

func (noTx) RunInTx(context.Context, func(db.Querier) error) error {
	return errors.New("unexpected transaction")
}

// bucketLimiter is a deterministic ClientLimiter: each bucket key starts with a fixed budget.
type bucketLimiter struct {
	budgets map[string]int
	keys    []string
}

func (l *bucketLimiter) Reserve(_ context.Context, buckets []rootlimit.Bucket) (rootlimit.Reservation, error) {
	key := buckets[0].Key
	l.keys = append(l.keys, key)
	if l.budgets[key] <= 0 {
		return nil, &rootlimit.Error{Bucket: key, RetryAfter: time.Second}
	}
	l.budgets[key]--
	return rootlimit.NoopReservation{}, nil
}

func TestDeviceFlowVerificationSharesTheClientsBucket(t *testing.T) {
	const clientID = "client-a"
	store := &verificationStore{row: db.GetDeviceAuthorizationByUserCodeRow{
		AppDeviceAuthorization: db.AppDeviceAuthorization{
			ID: uuid.New(), Status: "pending", ExpiresAt: time.Now().Add(time.Hour),
			RequestedScopes: []string{"tenant.read"},
		},
		ClientID: clientID, DisplayName: "Acme exporter",
	}}
	limiter := &bucketLimiter{budgets: map[string]int{ClientBucket(clientID): 2, ClientBucket("client-b"): 1}}
	svc, err := NewService(Options{
		Store: store, Tx: noTx{}, Crypto: op.NewAES256GCMCrypto([32]byte{}, "test"), Limiter: limiter,
	})
	require.NoError(t, err)
	ctx := context.Background()

	_, err = svc.Verification(ctx, uuid.New(), "BCDF-GHJK")
	require.NoError(t, err, "the first request fits the burst")
	require.NoError(t, svc.Decide(ctx, identity.Principal{}, Decide{UserCode: "BCDF-GHJK"}))

	_, err = svc.Verification(ctx, uuid.New(), "BCDF-GHJK")
	require.ErrorIs(t, err, rootlimit.ErrLimited)
	require.ErrorIs(t, svc.Decide(ctx, identity.Principal{}, Decide{UserCode: "BCDF-GHJK"}), rootlimit.ErrLimited,
		"both consent operations consume the same client bucket")

	store.row.ClientID = "client-b"
	_, err = svc.Verification(ctx, uuid.New(), "BCDF-GHJK")
	require.NoError(t, err, "another client has its own bucket")
	assert.Equal(t, []string{
		ClientBucket(clientID), ClientBucket(clientID), ClientBucket(clientID), ClientBucket(clientID),
		ClientBucket("client-b"),
	}, limiter.keys)
}

func TestCanonicalUserCode(t *testing.T) {
	for _, testCase := range []struct{ in, want string }{
		{"BCDF-GHJK", "BCDFGHJK"},
		{"bcdf-ghjk", "BCDFGHJK"},
		{" bcdf ghjk ", "BCDFGHJK"},
		{"BcDfGhJk", "BCDFGHJK"},
	} {
		assert.Equal(t, testCase.want, canonicalUserCode(testCase.in), testCase.in)
	}
}

func TestGrantable(t *testing.T) {
	requested := []string{"tenant.read", "domains.read", "offline_access"}
	approver := []string{"tenant.read", "domains.read", "members.read"}
	for _, testCase := range []struct {
		name    string
		granted []string
		want    []string
		wantErr error
	}{
		{"subset", []string{"tenant.read", "offline_access"}, []string{"offline_access", "tenant.read"}, nil},
		{"empty", nil, nil, ErrScopeNotAllowed},
		{"not requested", []string{"audit.read"}, nil, ErrScopeNotAllowed},
		{"not held by the approver", []string{"members.write"}, nil, ErrScopeNotAllowed},
		{"unknown scope", []string{"platform.admin"}, nil, ErrScopeNotAllowed},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := grantable(requested, approver, testCase.granted)
			if testCase.wantErr != nil {
				require.ErrorIs(t, err, testCase.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, testCase.want, got)
		})
	}
}

func TestCheckRequestedScopes(t *testing.T) {
	registered := []string{"tenant.read"}
	require.NoError(t, checkRequestedScopes(registered, []string{"tenant.read", "offline_access"}))
	require.Error(t, checkRequestedScopes(registered, []string{"domains.read"}))
	require.Error(t, checkRequestedScopes(registered, []string{"platform.admin"}))
}

func TestDescribeScopesKeepsRequestOrder(t *testing.T) {
	scopes := describeScopes([]string{"tenant.read", "offline_access", "not.a.scope"})
	require.Len(t, scopes, 2, "an unknown scope has no consent wording and is not shown")
	assert.Equal(t, "tenant.read", scopes[0].Scope)
	assert.NotEmpty(t, scopes[0].Description)
	assert.Equal(t, "offline_access", scopes[1].Scope)
}

// TestEveryRoleScopeHasConsentWording keeps the app scope catalog in step with
// the role bundles: a scope a member can hold must be grantable, or an app
// could never receive it.
func TestEveryRoleScopeHasConsentWording(t *testing.T) {
	for _, role := range []identity.Role{identity.RoleOwner, identity.RoleAdmin, identity.RoleOperator} {
		for _, scope := range identity.Scopes(role) {
			assert.True(t, identity.AppScopeAllowed(scope), "scope %q of role %s has no consent wording", scope, role)
		}
	}
}

// appTokenFixture is a fake store for the app-token principal.
type appTokenFixture struct {
	row  db.GetAppTokenRow
	role string
}

func (f *appTokenFixture) GetAppToken(context.Context, uuid.UUID) (db.GetAppTokenRow, error) {
	return f.row, nil
}

func (f *appTokenFixture) GetMemberRole(context.Context, db.GetMemberRoleParams) (string, error) {
	if f.role == "" {
		return "", pgx.ErrNoRows
	}
	return f.role, nil
}

func (f *appTokenFixture) TouchAppToken(context.Context, uuid.UUID) error { return nil }
func (f *appTokenFixture) TouchInstallation(context.Context, uuid.UUID) error {
	return nil
}

type fakeDecrypter struct {
	plaintext string
	err       error
}

func (d fakeDecrypter) Decrypt(string) (string, error) { return d.plaintext, d.err }

func TestAppTokensIntersectTheApproversScopesWithTheGrant(t *testing.T) {
	tokenID, installationID, tenantID := uuid.New(), uuid.New(), uuid.New()
	store := &appTokenFixture{
		row: db.GetAppTokenRow{
			AppToken: db.AppToken{ID: tokenID, ExpiresAt: time.Now().Add(time.Hour)},
			AppInstallation: db.AppInstallation{
				ID: installationID, TenantID: tenantID, Status: "active",
				GrantedScopes: []string{"tenant.read", "members.write", "audit.read"},
			},
			ClientStatus: "active",
		},
		role: "operator",
	}
	apps, err := identity.NewAppTokens(store, fakeDecrypter{plaintext: tokenID.String() + ":" + installationID.String()}, nil)
	require.NoError(t, err)

	p, err := apps.Authenticate(context.Background(), "irrelevant")
	require.NoError(t, err)
	assert.Equal(t, identity.App, p.Kind)
	assert.Equal(t, installationID, p.InstallationID)
	assert.Equal(t, tenantID, p.TenantID)
	// tenant.read is held by the operator and granted; members.write and audit.read
	// are granted but the operator does not hold them.
	assert.Equal(t, []string{"tenant.read"}, p.Scopes)
}

func TestAppTokensRefuseRevokedOrMismatchedTokens(t *testing.T) {
	tokenID, installationID := uuid.New(), uuid.New()
	plain := tokenID.String() + ":" + installationID.String()
	active := db.GetAppTokenRow{
		AppToken:        db.AppToken{ID: tokenID, ExpiresAt: time.Now().Add(time.Hour)},
		AppInstallation: db.AppInstallation{ID: installationID, Status: "active", GrantedScopes: []string{"tenant.read"}},
		ClientStatus:    "active",
	}
	revoked := active
	revoked.AppToken.RevokedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
	for _, testCase := range []struct {
		name    string
		row     db.GetAppTokenRow
		role    string
		plain   string
		wantErr error
	}{
		{"revoked", revoked, "owner", plain, identity.ErrUnauthenticated},
		{"wrong installation", active, "owner", tokenID.String() + ":" + uuid.New().String(), identity.ErrUnauthenticated},
		{"undecryptable", active, "owner", "", identity.ErrUnauthenticated},
		{"member removed", active, "", plain, identity.ErrUnauthenticated},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			store := &appTokenFixture{row: testCase.row, role: testCase.role}
			crypto := fakeDecrypter{plaintext: testCase.plain}
			if testCase.name == "undecryptable" {
				crypto.err = errors.New("bad token")
			}
			apps, err := identity.NewAppTokens(store, crypto, nil)
			require.NoError(t, err)
			_, err = apps.Authenticate(context.Background(), "token")
			require.ErrorIs(t, err, testCase.wantErr)
		})
	}
}
