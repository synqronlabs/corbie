// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package passkey

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"uuid"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/identity"
	"corbie.sh/identity/signin"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

const (
	testDashboard = "https://example.org/auth/callback"
	testCode      = "cbc_test_passkey_code"
)

// memoryStore is signin.Store in memory, single-use like Valkey's GETDEL.
type memoryStore struct {
	mu      sync.Mutex
	entries map[string][]byte
}

func newMemoryStore() *memoryStore { return &memoryStore{entries: map[string][]byte{}} }

func (m *memoryStore) Put(_ context.Context, key string, value []byte, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.entries[key]; exists {
		return errors.New("memory store: key exists")
	}
	m.entries[key] = value
	return nil
}

func (m *memoryStore) Take(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.entries[key]
	if !ok {
		return nil, signin.ErrMissing
	}
	delete(m.entries, key)
	return value, nil
}

type fakeCodes struct {
	userID     uuid.UUID
	identityID uuid.UUID
	challenge  string
}

func (f *fakeCodes) ValidateReturnTo(raw string) (string, error) {
	if raw != testDashboard {
		return "", signin.ErrReturnURL
	}
	return raw, nil
}

func (f *fakeCodes) MintCode(_ context.Context, userID, identityID uuid.UUID, challenge string) (string, error) {
	f.userID, f.identityID, f.challenge = userID, identityID, challenge
	return testCode, nil
}

type passkeyFixture struct {
	svc   *Service
	q     *db.Queries
	pool  *pgxpool.Pool
	store *memoryStore
	codes *fakeCodes
}

func newPasskeyFixture(t *testing.T) passkeyFixture {
	t.Helper()
	pool := testutil.NewPostgresPool(t)
	q := db.New(pool)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	party, err := webauthn.New(&webauthn.Config{
		RPID: "example.org", RPDisplayName: "Corbie Test", RPOrigins: []string{"https://example.org"},
	})
	require.NoError(t, err)
	store, codes := newMemoryStore(), &fakeCodes{}
	svc, err := NewService(Options{WebAuthn: party, Store: store, Queries: q, Tx: tx, Codes: codes, RPID: "example.org"})
	require.NoError(t, err)
	return passkeyFixture{svc: svc, q: q, pool: pool, store: store, codes: codes}
}

func (f passkeyFixture) user(t *testing.T) db.User {
	t.Helper()
	row, err := f.q.CreateUser(context.Background(), db.CreateUserParams{DisplayName: "Ada"})
	require.NoError(t, err)
	return row
}

func (f passkeyFixture) putRegistration(t *testing.T, userID uuid.UUID, challenge string) string {
	t.Helper()
	ceremony := "reg-" + uuid.New().String()
	state := registrationState{UserID: userID, Session: webauthn.SessionData{
		Challenge: challenge, UserID: userID[:], UserVerification: protocol.VerificationRequired,
		CredParams: []protocol.CredentialParameter{{Type: protocol.PublicKeyCredentialType, Algorithm: webauthncose.AlgES256}},
		Expires:    time.Now().Add(5 * time.Minute),
	}}
	require.NoError(t, f.svc.put(context.Background(), registerKey+ceremony, state))
	return ceremony
}

func (f passkeyFixture) putSignIn(t *testing.T, challenge string) string {
	t.Helper()
	ceremony := "login-" + uuid.New().String()
	state := signInState{
		Session: webauthn.SessionData{
			Challenge: challenge, UserVerification: protocol.VerificationPreferred,
			Expires: time.Now().Add(5 * time.Minute),
		},
		ReturnTo: testDashboard, Challenge: "dashboard-PKCE-challenge",
	}
	require.NoError(t, f.svc.put(context.Background(), signInKey+ceremony, state))
	return ceremony
}

func (f passkeyFixture) register(t *testing.T, userID uuid.UUID) db.UserIdentity {
	t.Helper()
	body, challenge, _ := registrationVector(t)
	ceremony := f.putRegistration(t, userID, challenge)
	created, err := f.svc.FinishRegistration(context.Background(), userID, ceremony, body)
	require.NoError(t, err)
	return created
}

func TestIntegrationPasskeyRegistrationAndSignIn(t *testing.T) {
	f := newPasskeyFixture(t)
	ctx := context.Background()
	user := f.user(t)
	body, challenge, credentialID := registrationVector(t)
	ceremony := f.putRegistration(t, user.ID, challenge)

	created, err := f.svc.FinishRegistration(ctx, user.ID, ceremony, body)
	require.NoError(t, err)
	assert.Equal(t, "webauthn", created.ProviderKind)
	assert.Equal(t, base64.RawURLEncoding.EncodeToString(credentialID), created.Subject)
	stored, err := f.q.GetWebAuthnCredential(ctx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(0), stored.SignCount)
	var action, kind string
	require.NoError(t, f.pool.QueryRow(ctx, `SELECT action, details->>'provider_kind' FROM audit_log WHERE resource_id = $1`, created.ID.String()).Scan(&action, &kind))
	assert.Equal(t, "identity.link", action)
	assert.Equal(t, "webauthn", kind)

	_, err = f.svc.FinishRegistration(ctx, user.ID, ceremony, body)
	require.ErrorIs(t, err, ErrCeremony, "a ceremony is used once")

	loginBody, loginChallenge := loginVector(t, user.ID[:])
	loginCeremony := f.putSignIn(t, loginChallenge)
	redirect, err := f.svc.FinishSignIn(ctx, loginCeremony, loginBody)
	require.NoError(t, err)
	assert.Contains(t, redirect, "code="+testCode)
	assert.Equal(t, user.ID, f.codes.userID)
	assert.Equal(t, created.ID, f.codes.identityID)
	assert.Equal(t, "dashboard-PKCE-challenge", f.codes.challenge)
	stored, err = f.q.GetWebAuthnCredential(ctx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(0), stored.SignCount, "the assertion's counter is written back")

	_, err = f.svc.FinishSignIn(ctx, loginCeremony, loginBody)
	require.ErrorIs(t, err, ErrCeremony, "a sign-in ceremony is used once")
}

func TestIntegrationPasskeyWriteBackUpdatesTheCredential(t *testing.T) {
	f := newPasskeyFixture(t)
	ctx := context.Background()
	created := f.register(t, f.user(t).ID)
	stored, err := f.q.GetWebAuthnCredential(ctx, created.ID)
	require.NoError(t, err)
	var credential webauthn.Credential
	require.NoError(t, json.Unmarshal(stored.Credential, &credential))
	credential.Authenticator.SignCount = 25
	require.NoError(t, f.svc.writeBack(ctx, created.ID, &credential))
	stored, err = f.q.GetWebAuthnCredential(ctx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(25), stored.SignCount)
}

func TestIntegrationPasskeyRefusesAnExpiredCeremony(t *testing.T) {
	f := newPasskeyFixture(t)
	ctx := context.Background()
	user := f.user(t)
	expired := time.Now().Add(-time.Minute)
	ceremony := "reg-expired"
	state := registrationState{UserID: user.ID, Session: webauthn.SessionData{
		Challenge: "expired", UserID: user.ID[:], Expires: expired,
	}}
	require.NoError(t, f.svc.put(ctx, registerKey+ceremony, state))
	body, _, _ := registrationVector(t)
	_, err := f.svc.FinishRegistration(ctx, user.ID, ceremony, body)
	require.ErrorIs(t, err, ErrCeremony)

	signInCeremony := "login-expired"
	signIn := signInState{Session: webauthn.SessionData{Challenge: "expired", Expires: expired}}
	require.NoError(t, f.svc.put(ctx, signInKey+signInCeremony, signIn))
	_, err = f.svc.FinishSignIn(ctx, signInCeremony, body)
	require.ErrorIs(t, err, ErrCeremony)
}

func TestIntegrationPasskeyRegistrationReusesNoCredential(t *testing.T) {
	f := newPasskeyFixture(t)
	ctx := context.Background()
	f.register(t, f.user(t).ID)
	other := f.user(t)
	body, challenge, _ := registrationVector(t)
	ceremony := f.putRegistration(t, other.ID, challenge)
	_, err := f.svc.FinishRegistration(ctx, other.ID, ceremony, body)
	require.ErrorIs(t, err, identity.ErrSignInMethodLinked, "a credential belongs to one account")
}

func TestIntegrationPasskeySignInRefusesAnUnknownCredential(t *testing.T) {
	f := newPasskeyFixture(t)
	ctx := context.Background()
	user := f.user(t)
	f.register(t, user.ID)
	body, challenge := loginVector(t, user.ID[:])
	ceremony := f.putSignIn(t, challenge)
	// Change only the credential ID; the signature is then for a credential the user does not own.
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(body, &parsed))
	parsed["rawId"] = base64.RawURLEncoding.EncodeToString([]byte("not-a-credential"))
	body, err := json.Marshal(parsed)
	require.NoError(t, err)
	_, err = f.svc.FinishSignIn(ctx, ceremony, body)
	require.ErrorIs(t, err, ErrAuthentication)
}

func TestIntegrationPasskeyRefusesADisabledUser(t *testing.T) {
	f := newPasskeyFixture(t)
	ctx := context.Background()
	user := f.user(t)
	f.register(t, user.ID)
	_, err := f.pool.Exec(ctx, `UPDATE users SET status = 'disabled' WHERE id = $1`, user.ID)
	require.NoError(t, err)
	body, challenge := loginVector(t, user.ID[:])
	ceremony := f.putSignIn(t, challenge)
	_, err = f.svc.FinishSignIn(ctx, ceremony, body)
	require.ErrorIs(t, err, ErrAuthentication)

	regBody, regChallenge, _ := registrationVector(t)
	regCeremony := f.putRegistration(t, user.ID, regChallenge)
	_, err = f.svc.FinishRegistration(ctx, user.ID, regCeremony, regBody)
	require.ErrorIs(t, err, identity.ErrUnauthenticated)
}
