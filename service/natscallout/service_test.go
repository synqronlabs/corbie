// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	messaging "corbie.sh/bus"
)

// testIdentity holds the key material one callout exchange needs.
type testIdentity struct {
	issuer        nkeys.KeyPair
	server        nkeys.KeyPair
	serverXKey    nkeys.KeyPair
	calloutXKey   nkeys.KeyPair
	serverID      string
	serverXKeyPub string
	userNkey      string
}

func newTestIdentity(t *testing.T) testIdentity {
	t.Helper()
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	server, err := nkeys.CreateServer()
	require.NoError(t, err)
	// The server's curve keypair is separate from its identity keypair; only a
	// curve key can seal or open callout payloads.
	serverXKey, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	calloutXKey, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	user, err := nkeys.CreateUser()
	require.NoError(t, err)

	serverID, err := server.PublicKey()
	require.NoError(t, err)
	serverXKeyPub, err := serverXKey.PublicKey()
	require.NoError(t, err)
	userNkey, err := user.PublicKey()
	require.NoError(t, err)

	return testIdentity{
		issuer:        issuer,
		server:        server,
		serverXKey:    serverXKey,
		calloutXKey:   calloutXKey,
		serverID:      serverID,
		serverXKeyPub: serverXKeyPub,
		userNkey:      userNkey,
	}
}

// request builds and signs an authorization request with the default key prefix.
func (id testIdentity) request(t *testing.T, secret string) []byte {
	t.Helper()
	return id.requestFor(t, "crb_key", secret)
}

// requestFor builds a request for a specific listener credential prefix. The prefix is the
// failure budget's identity, so tests that exercise lockouts need to vary it.
func (id testIdentity) requestFor(t *testing.T, prefix, secret string) []byte {
	t.Helper()
	claims := jwt.NewAuthorizationRequestClaims(id.userNkey)
	claims.UserNkey = id.userNkey
	claims.Server.ID = id.serverID
	claims.ConnectOptions.Username = prefix
	claims.ConnectOptions.Password = secret
	// The server reports the address it sees, which behind the ingress is the
	// ingress pod; the callout must not use it as an identity.
	claims.ClientInformation.Host = "10.42.0.7:41000"

	token, err := claims.Encode(id.server)
	require.NoError(t, err)
	return []byte(token)
}

// handler builds a handler with the supplied key material.
func (id testIdentity) handler(t *testing.T, store Store, lockouts Lockouts) *Handler {
	t.Helper()
	verifier := newTestVerifier(t, store, lockouts, time.Minute)
	handler, err := NewHandler(verifier, id.issuer, nil, HandlerConfig{JWTLifetime: time.Hour})
	require.NoError(t, err)
	return handler
}

func TestHandlerLockIsScopedToTheFailingCredential(t *testing.T) {
	identity := newTestIdentity(t)
	budget, err := NewMemoryLockouts(LockoutPolicy{LockoutDuration: time.Minute, RatePerMinute: 1, Burst: 1})
	require.NoError(t, err)
	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeMTA, true),
		candidate(t, "other-secret", "tenant-2", "listener-2", ListenerTypeMTA, true),
	}}
	handler := identity.handler(t, store, budget)
	ctx := context.Background()

	// Two failures against one credential exceed its burst and lock it.
	for range 2 {
		_, err := handler.Handle(ctx, identity.requestFor(t, "crb_locked", "wrong-secret"), "")
		require.NoError(t, err)
	}
	locked, err := budget.Locked(ctx, "crb_locked")
	require.NoError(t, err)
	require.True(t, locked)

	// A different credential is unaffected: the budget is per key prefix, so one
	// attacker's bad keys cannot lock out other clients. Both keys resolve from
	// the same store, so this isolates the budget rather than the lookup.
	response, err := handler.Handle(ctx, identity.requestFor(t, "crb_other", "other-secret"), "")
	require.NoError(t, err)
	envelope, err := jwt.DecodeAuthorizationResponseClaims(string(response))
	require.NoError(t, err)
	assert.NotEmpty(t, envelope.Jwt, "an unrelated credential must still be admitted")
}

func TestHandlerIssuesListenerScopedUserJWT(t *testing.T) {
	identity := newTestIdentity(t)
	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeMTA, true),
	}}
	handler := identity.handler(t, store, nil)

	response, err := handler.Handle(context.Background(), identity.request(t, "correct-secret"), "")
	require.NoError(t, err)

	envelope, err := jwt.DecodeAuthorizationResponseClaims(string(response))
	require.NoError(t, err)
	assert.Equal(t, identity.serverID, envelope.Audience, "a response must not be replayable against another server")
	assert.Equal(t, identity.userNkey, envelope.Subject)
	assert.Empty(t, envelope.Error)
	require.NotEmpty(t, envelope.Jwt)

	claims, err := jwt.DecodeUserClaims(envelope.Jwt)
	require.NoError(t, err)
	assert.Equal(t, identity.userNkey, claims.Subject)
	assert.Equal(t, DefaultClientAccount, claims.Audience, "the audience is what places the connection in the client account")
	assert.Equal(t, []string{"WEBSOCKET"}, []string(claims.AllowedConnectionTypes))
	// The library stamps issued-at when it encodes, so the lifetime is asserted
	// against the observed pair rather than against an injected clock.
	assert.InDelta(t, int64(time.Hour/time.Second), claims.Expires-claims.IssuedAt, 2,
		"the jwt lifetime bounds how long a revoked key stays connected")
}

func TestHandlerGrantsOnlyItsOwnConsumersPullAndAckSubjects(t *testing.T) {
	identity := newTestIdentity(t)
	const listenerID = "listener-1"
	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", listenerID, ListenerTypeSubmission, true),
	}}
	handler := identity.handler(t, store, nil)

	response, err := handler.Handle(context.Background(), identity.request(t, "correct-secret"), "")
	require.NoError(t, err)
	envelope, err := jwt.DecodeAuthorizationResponseClaims(string(response))
	require.NoError(t, err)
	claims, err := jwt.DecodeUserClaims(envelope.Jwt)
	require.NoError(t, err)

	durable := messaging.ClientNotifyDurableName(listenerID)
	perms := claims.Permissions

	assert.ElementsMatch(t, []string{
		"$JS.API.INFO",
		"$JS.API.CONSUMER.MSG.NEXT.CLIENT_NOTIFY." + durable,
		"$JS.API.CONSUMER.INFO.CLIENT_NOTIFY." + durable,
		"$JS.ACK.CLIENT_NOTIFY." + durable + ".>",
	}, perms.Pub.Allow)
	assert.Equal(t, []string{"_INBOX." + listenerID + ".>"}, []string(perms.Sub.Allow),
		"the inbox must be the listener's own prefix, never a shared _INBOX.>")

	// Every grant is enumerated. Anything not named is denied, so the dangerous
	// subjects must be absent rather than merely unused.
	for _, subject := range perms.Pub.Allow {
		assert.NotContains(t, subject, "CONSUMER.CREATE")
		assert.NotContains(t, subject, "STREAM.")
		assert.NotEqual(t, "$JS.API.>", subject)
		if subject != "$JS.API.INFO" {
			assert.Contains(t, subject, messaging.ClientNotifyStreamName,
				"every consumer subject must name the notification stream")
		}
	}
	for _, subject := range perms.Sub.Allow {
		assert.NotContains(t, subject, "CONSUMER")
		assert.NotEqual(t, "_INBOX.>", subject)
		assert.NotEqual(t, ">", subject)
	}
	assert.Empty(t, perms.Pub.Deny)
	assert.Empty(t, perms.Sub.Deny)
	assert.Nil(t, perms.Resp, "a notification client has no request-response service to answer")
}

func TestHandlerRefusesInvalidCredentialsWithoutRevealingWhy(t *testing.T) {
	identity := newTestIdentity(t)
	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeMTA, true),
	}}
	handler := identity.handler(t, store, nil)

	response, err := handler.Handle(context.Background(), identity.request(t, "wrong-secret"), "")
	require.NoError(t, err, "a credential refusal is a correct answer, not an infrastructure failure")

	envelope, err := jwt.DecodeAuthorizationResponseClaims(string(response))
	require.NoError(t, err)
	assert.Equal(t, refusalReason, envelope.Error)
	assert.Empty(t, envelope.Jwt)
	assert.NotContains(t, envelope.Error, "listener")
	assert.NotContains(t, strings.ToLower(envelope.Error), "prefix")
}

func TestHandlerRefusesWhenNotificationsAreDisabled(t *testing.T) {
	identity := newTestIdentity(t)
	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeSubmission, false),
	}}
	handler := identity.handler(t, store, nil)

	response, err := handler.Handle(context.Background(), identity.request(t, "correct-secret"), "")
	require.NoError(t, err)
	envelope, err := jwt.DecodeAuthorizationResponseClaims(string(response))
	require.NoError(t, err)
	assert.Equal(t, refusalReason, envelope.Error)
	assert.Empty(t, envelope.Jwt)
}

func TestHandlerFailsClosedOnStoreAndBudgetFailures(t *testing.T) {
	identity := newTestIdentity(t)

	storeFailure := identity.handler(t, &fakeStore{err: assert.AnError}, nil)
	response, err := storeFailure.Handle(context.Background(), identity.request(t, "correct-secret"), "")
	require.Error(t, err)
	assert.Nil(t, response, "an infrastructure failure must produce no verdict at all")

	budgetFailure := identity.handler(t, &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeMTA, true),
	}}, failingLockouts{err: assert.AnError})
	response, err = budgetFailure.Handle(context.Background(), identity.request(t, "correct-secret"), "")
	require.Error(t, err)
	assert.Nil(t, response)
}

func TestHandlerRefusesMalformedRequests(t *testing.T) {
	identity := newTestIdentity(t)
	handler := identity.handler(t, &fakeStore{}, nil)

	_, err := handler.Handle(context.Background(), nil, "")
	require.Error(t, err)

	_, err = handler.Handle(context.Background(), []byte("not a jwt"), "")
	require.Error(t, err)
}

func TestHandlerSealsBothDirectionsWhenXKeyIsConfigured(t *testing.T) {
	identity := newTestIdentity(t)
	calloutPublic, err := identity.calloutXKey.PublicKey()
	require.NoError(t, err)

	verifier := newTestVerifier(t, &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeMTA, true),
	}}, nil, time.Minute)
	handler, err := NewHandler(verifier, identity.issuer, identity.calloutXKey, HandlerConfig{JWTLifetime: time.Hour})
	require.NoError(t, err)

	// The server seals the request to the callout's public xkey and tells the
	// callout which public key to seal the answer to.
	request := jwt.NewAuthorizationRequestClaims(identity.userNkey)
	request.Server.ID = identity.serverID
	request.Server.XKey = identity.serverXKeyPub
	request.ConnectOptions.Username = "crb_key"
	request.ConnectOptions.Password = "correct-secret"
	token, err := request.Encode(identity.server)
	require.NoError(t, err)
	sealedRequest, err := identity.serverXKey.Seal([]byte(token), calloutPublic)
	require.NoError(t, err)

	sealedResponse, err := handler.Handle(context.Background(), sealedRequest, identity.serverXKeyPub)
	require.NoError(t, err)

	plain, err := identity.serverXKey.Open(sealedResponse, calloutPublic)
	require.NoError(t, err, "the response must be sealed to the server's xkey")
	envelope, err := jwt.DecodeAuthorizationResponseClaims(string(plain))
	require.NoError(t, err)
	assert.NotEmpty(t, envelope.Jwt)
}

func TestHandlerRefusesUnsealedRequestWhenSealingIsConfigured(t *testing.T) {
	identity := newTestIdentity(t)
	verifier := newTestVerifier(t, &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeMTA, true),
	}}, nil, time.Minute)
	handler, err := NewHandler(verifier, identity.issuer, identity.calloutXKey, HandlerConfig{JWTLifetime: time.Hour})
	require.NoError(t, err)

	// A sealed server always sends its xkey header. An unsealed payload with no
	// header means the topology is misconfigured, and answering in the clear
	// would publish the credential's verdict channel.
	_, err = handler.Handle(context.Background(), identity.request(t, "correct-secret"), "")
	require.Error(t, err)
}

func TestHandlerRefusesSealedResponseWithoutLocalXKey(t *testing.T) {
	identity := newTestIdentity(t)
	handler := identity.handler(t, &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeMTA, true),
	}}, nil)

	request := jwt.NewAuthorizationRequestClaims(identity.userNkey)
	request.Server.ID = identity.serverID
	request.Server.XKey = identity.serverXKeyPub
	request.ConnectOptions.Username = "crb_key"
	request.ConnectOptions.Password = "correct-secret"
	token, err := request.Encode(identity.server)
	require.NoError(t, err)

	response, err := handler.Handle(context.Background(), []byte(token), "")
	require.Error(t, err, "a server expecting a sealed answer must not receive a cleartext one")
	assert.Nil(t, response)
}

func TestMemoryLockoutsLockExpiry(t *testing.T) {
	budget, err := NewMemoryLockouts(LockoutPolicy{LockoutDuration: time.Minute, RatePerMinute: 1, Burst: 1})
	require.NoError(t, err)
	now := time.Now()
	budget.now = func() time.Time { return now }

	ctx := context.Background()
	locked, err := budget.RecordFailure(ctx, "203.0.113.9")
	require.NoError(t, err)
	assert.False(t, locked, "the first failure is within the burst")
	locked, err = budget.RecordFailure(ctx, "203.0.113.9")
	require.NoError(t, err)
	assert.True(t, locked)

	now = now.Add(2 * time.Minute)
	isLocked, err := budget.Locked(ctx, "203.0.113.9")
	require.NoError(t, err)
	assert.False(t, isLocked, "the lock must expire")
}
