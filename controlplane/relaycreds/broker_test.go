// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relaycreds_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/controlplane/relaycreds"
	"corbie.sh/delivery/relaygrant"
	"corbie.sh/delivery/smtp"
	db "corbie.sh/store/postgres/gen"
)

var testNow = time.Unix(1_800_000_000, 0).UTC()

type authorizations struct {
	row  db.AuthorizeRelayCredentialFetchRow
	err  error
	asks []db.AuthorizeRelayCredentialFetchParams
}

func (a *authorizations) AuthorizeRelayCredentialFetch(_ context.Context, arg db.AuthorizeRelayCredentialFetchParams) (db.AuthorizeRelayCredentialFetchRow, error) {
	a.asks = append(a.asks, arg)
	return a.row, a.err
}

type smarthosts struct {
	host    smtp.Smarthost
	err     error
	lookups int
}

func (s *smarthosts) Lookup(context.Context, uuid.UUID, string) (smtp.Smarthost, error) {
	s.lookups++
	return s.host, s.err
}

type fixture struct {
	grants *relaygrant.Signer
	auth   *authorizations
	hosts  *smarthosts
	broker *relaycreds.Broker
	agent  uuid.UUID
	tenant uuid.UUID
	pool   uuid.UUID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	grants, err := relaygrant.NewSigner(relaygrant.Keys{ActiveKID: "g1", Keys: map[string][]byte{"g1": bytes.Repeat([]byte("g"), 32)}})
	require.NoError(t, err)
	f := &fixture{
		grants: grants,
		auth:   &authorizations{row: db.AuthorizeRelayCredentialFetchRow{AgentHoldsPool: true, PoolServesWorkspace: true}},
		hosts:  &smarthosts{host: smtp.Smarthost{Host: "smtp.relay.example", Port: 587, Username: "user", Password: "pass"}},
		agent:  uuid.New(), tenant: uuid.New(), pool: uuid.New(),
	}
	f.broker, err = relaycreds.New(relaycreds.Options{Grants: grants, Store: f.auth, Smarthosts: f.hosts, Logger: slog.New(slog.DiscardHandler), Clock: func() time.Time { return testNow }})
	require.NoError(t, err)
	return f
}

func (f *fixture) request(t *testing.T, expires time.Time) *events.RelayCredentialRequest {
	t.Helper()
	signed, err := f.grants.Sign(relaygrant.Grant{TenantID: f.tenant, RelayRef: "relay-primary", TaskID: uuid.New().String(), Expires: expires})
	require.NoError(t, err)
	return &events.RelayCredentialRequest{Grant: signed, PoolId: f.pool.String()}
}

func TestBrokerAnswersAnAuthorizedRequest(t *testing.T) {
	f := newFixture(t)

	got := f.broker.Answer(t.Context(), f.agent, f.request(t, testNow.Add(time.Hour)))

	assert.Equal(t, "smtp.relay.example", got.GetHost())
	assert.Equal(t, uint32(587), got.GetPort())
	assert.Equal(t, "user", got.GetUsername())
	assert.Equal(t, "pass", got.GetPassword())
	assert.Empty(t, got.GetRefusal())
	require.Len(t, f.auth.asks, 1)
	assert.Equal(t, f.agent, f.auth.asks[0].AgentID)
	assert.Equal(t, f.tenant, f.auth.asks[0].TenantID, "the workspace comes from the grant")
	assert.Equal(t, f.pool, *f.auth.asks[0].PoolID)
}

func TestBrokerRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate  func(*testing.T, *fixture, *events.RelayCredentialRequest)
		refusal string
	}{
		"an expired grant": {func(t *testing.T, f *fixture, r *events.RelayCredentialRequest) {
			t.Helper()
			r.Grant = f.request(t, testNow).GetGrant()
		}, relaygrant.RefusalInvalidGrant},
		"a forged grant": {func(_ *testing.T, _ *fixture, r *events.RelayCredentialRequest) {
			r.Grant.Mac = bytes.Repeat([]byte{1}, 32)
		}, relaygrant.RefusalInvalidGrant},
		"no grant": {func(_ *testing.T, _ *fixture, r *events.RelayCredentialRequest) { r.Grant = nil }, relaygrant.RefusalInvalidGrant},
		"no pool":  {func(_ *testing.T, _ *fixture, r *events.RelayCredentialRequest) { r.PoolId = "" }, relaygrant.RefusalNotAuthorized},
		"an agent outside the pool": {func(_ *testing.T, f *fixture, _ *events.RelayCredentialRequest) {
			f.auth.row.AgentHoldsPool = false
		}, relaygrant.RefusalNotAuthorized},
		"a pool that does not serve the workspace": {func(_ *testing.T, f *fixture, _ *events.RelayCredentialRequest) {
			f.auth.row.PoolServesWorkspace = false
		}, relaygrant.RefusalNotAuthorized},
		"a store error": {func(_ *testing.T, f *fixture, _ *events.RelayCredentialRequest) {
			f.auth.err = errors.New("boom")
		}, relaygrant.RefusalUnavailable},
		"an inactive relay": {func(_ *testing.T, f *fixture, _ *events.RelayCredentialRequest) {
			f.hosts.err = smtp.ErrRelayInactive
		}, relaygrant.RefusalRelayInactive},
		"a secret store error": {func(_ *testing.T, f *fixture, _ *events.RelayCredentialRequest) {
			f.hosts.err = errors.New("vault sealed")
		}, relaygrant.RefusalUnavailable},
		"a relay without a port": {func(_ *testing.T, f *fixture, _ *events.RelayCredentialRequest) {
			f.hosts.host.Port = 0
		}, relaygrant.RefusalUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			req := f.request(t, testNow.Add(time.Hour))
			tc.mutate(t, f, req)

			got := f.broker.Answer(t.Context(), f.agent, req)

			assert.Equal(t, tc.refusal, got.GetRefusal())
			assert.Empty(t, got.GetUsername())
			assert.Empty(t, got.GetPassword(), "a refusal carries no credentials")
		})
	}
}

func TestBrokerReadsNoCredentialsForAnUnauthorizedAgent(t *testing.T) {
	f := newFixture(t)
	f.auth.row.AgentHoldsPool = false

	f.broker.Answer(t.Context(), f.agent, f.request(t, testNow.Add(time.Hour)))

	assert.Zero(t, f.hosts.lookups)
}

func TestNewRequiresItsDependencies(t *testing.T) {
	_, err := relaycreds.New(relaycreds.Options{})
	require.Error(t, err)
}
