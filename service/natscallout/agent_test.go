// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"uuid"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	messaging "corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
)

type agentRows struct {
	agents []db.ListActiveEdgeAgentsByCredentialRow
	pools  []uuid.UUID
	err    error
	asked  *string
}

func (r *agentRows) ListActiveEdgeAgentsByCredential(_ context.Context, ref *string) ([]db.ListActiveEdgeAgentsByCredentialRow, error) {
	r.asked = ref
	return r.agents, r.err
}

func (r *agentRows) ListEdgeAgentPoolIDs(context.Context, *uuid.UUID) ([]uuid.UUID, error) {
	return r.pools, nil
}

func signedOptions(t *testing.T, key nkeys.KeyPair, nonce string) jwt.ConnectOptions {
	t.Helper()
	public, err := key.PublicKey()
	require.NoError(t, err)
	sig, err := key.Sign([]byte(nonce))
	require.NoError(t, err)
	return jwt.ConnectOptions{Nkey: public, SignedNonce: base64.RawURLEncoding.EncodeToString(sig)}
}

func TestVerifyAgentAdmitsTheOneActiveAgentWithTheKey(t *testing.T) {
	key, err := nkeys.CreateUser()
	require.NoError(t, err)
	agentID, pool := uuid.New(), uuid.New()
	rows := &agentRows{agents: []db.ListActiveEdgeAgentsByCredentialRow{{ID: agentID, Name: "edge-1"}}, pools: []uuid.UUID{pool}}

	grant, err := verifyAgent(context.Background(), rows, signedOptions(t, key, "nonce-1"), "nonce-1")

	require.NoError(t, err)
	assert.Equal(t, AgentGrant{AgentID: agentID, Name: "edge-1", Pools: []uuid.UUID{pool}}, grant)
	public, _ := key.PublicKey()
	assert.Equal(t, public, *rows.asked, "the agent is looked up by its public key")
}

func TestVerifyAgentRefuses(t *testing.T) {
	key, err := nkeys.CreateUser()
	require.NoError(t, err)
	other, err := nkeys.CreateUser()
	require.NoError(t, err)
	one := []db.ListActiveEdgeAgentsByCredentialRow{{ID: uuid.New()}}
	cases := map[string]struct {
		opts  jwt.ConnectOptions
		nonce string
		rows  *agentRows
	}{
		"a signature over another nonce": {signedOptions(t, key, "old"), "new", &agentRows{agents: one}},
		"another key's signature": {func() jwt.ConnectOptions {
			o := signedOptions(t, other, "n")
			o.Nkey, _ = key.PublicKey()
			return o
		}(), "n", &agentRows{agents: one}},
		"no signature":                     {jwt.ConnectOptions{Nkey: func() string { p, _ := key.PublicKey(); return p }()}, "n", &agentRows{agents: one}},
		"no active agent with the key":     {signedOptions(t, key, "n"), "n", &agentRows{}},
		"a key that two agents hold":       {signedOptions(t, key, "n"), "n", &agentRows{agents: append(one, one[0])}},
		"an account key instead of a user": {jwt.ConnectOptions{Nkey: "ABJHLOVMPA4CI6R5KLNGOB4GSLNIY7IOUPAJC4YFNDLQVIOBYQGUWVLA", SignedNonce: "x"}, "n", &agentRows{agents: one}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := verifyAgent(context.Background(), tc.rows, tc.opts, tc.nonce)
			require.ErrorIs(t, err, ErrUnknownAgent)
		})
	}
}

func TestVerifyAgentFailsClosedOnAStoreError(t *testing.T) {
	key, err := nkeys.CreateUser()
	require.NoError(t, err)
	_, err = verifyAgent(context.Background(), &agentRows{err: errors.New("db down")}, signedOptions(t, key, "n"), "n")
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrUnknownAgent, "an outage is not a refusal the server should cache as one")
}

func TestAgentUserJWTCarriesTheTableAndExpires(t *testing.T) {
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	subject, _ := user.PublicKey()
	grant := AgentGrant{AgentID: uuid.New(), Name: "edge-1", Pools: []uuid.UUID{uuid.New()}}
	now := time.Unix(1_800_000_000, 0)

	token, err := agentUserJWT(issuer, subject, grant, "BUS", time.Minute, now)
	require.NoError(t, err)
	claims, err := jwt.DecodeUserClaims(token)
	require.NoError(t, err)

	assert.Equal(t, "BUS", claims.Audience)
	assert.Equal(t, now.Add(time.Minute).Unix(), claims.Expires)
	assert.Contains(t, claims.Pub.Allow, "$JS.API.CONSUMER.MSG.NEXT."+messaging.PoolStreamName(grant.Pools[0])+".edge")
	assert.Contains(t, claims.Pub.Allow, messaging.OutcomeSubject(grant.AgentID))
	assert.Contains(t, claims.Pub.Allow, messaging.RelayCredentialsSubject(grant.AgentID), "an agent asks for relay credentials on its own subject")
	assert.Contains(t, claims.Pub.Allow, "$JS.API.STREAM.MSG.GET.OBJ_SPOOL")
	assert.Contains(t, claims.Pub.Allow, "$JS.API.DIRECT.GET.OBJ_SPOOL.$O.SPOOL.M.*", "old agents keep direct get during rollout")
	assert.Equal(t, jwt.StringList{AgentInboxPrefix(grant.AgentID) + ".>"}, claims.Sub.Allow)
	assert.Empty(t, claims.Pub.Deny, "the grant is an allow list; everything else is refused")
	for _, subject := range claims.Pub.Allow {
		assert.NotContains(t, subject, "STREAM.CREATE")
		assert.NotContains(t, subject, "STREAM.DELETE")
		assert.NotContains(t, subject, "STREAM.PURGE")
	}
}
