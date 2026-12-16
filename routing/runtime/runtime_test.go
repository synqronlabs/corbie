// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/httpcall"
	"corbie.sh/routing/luabox"
	"corbie.sh/routing/policy"
	secretstore "corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

type stubStore struct {
	script        db.GetActiveListenerScriptRow
	scriptErr     error
	scriptLookups int
	tenantLookups int
	endpoint      db.WebhookEndpoint
}

func (s *stubStore) GetActiveListenerScript(context.Context, uuid.UUID) (db.GetActiveListenerScriptRow, error) {
	s.scriptLookups++
	return s.script, s.scriptErr
}

func (s *stubStore) GetTenant(_ context.Context, id uuid.UUID) (db.Tenant, error) {
	s.tenantLookups++
	return db.Tenant{ID: id, Slug: "acme"}, nil
}

func (s *stubStore) GetWebhookEndpointByRef(context.Context, db.GetWebhookEndpointByRefParams) (db.WebhookEndpoint, error) {
	return s.endpoint, nil
}

type stubSecrets struct {
	secret      secretstore.WebhookEndpointSecret
	credentials map[string]string
}

func (s stubSecrets) GetWebhookEndpoint(context.Context, uuid.UUID, string) (secretstore.WebhookEndpointSecret, error) {
	return s.secret, nil
}

func (s stubSecrets) GetWebhookEndpointCredential(_ context.Context, _ uuid.UUID, ref string) (string, error) {
	value, ok := s.credentials[ref]
	if !ok {
		return "", errors.New("credential missing")
	}
	return value, nil
}

func newEngine(t *testing.T) *luabox.Engine {
	t.Helper()
	engine, err := luabox.NewEngine(context.Background())
	if errors.Is(err, luabox.ErrGuestUnavailable) {
		t.Skip("SKIPPING routing runtime tests: guest artifact missing; run make luabox-wasm")
	}
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Close(context.Background()) })
	return engine
}

func facts(listenerType string) *mailfacts.Facts {
	return &mailfacts.Facts{
		ListenerID: uuid.New(), ListenerType: listenerType, TenantSlug: "acme",
		MailFrom: "a@example.net", RcptTo: []string{"b@example.org"}, Rcpt: "b@example.org", ReceivedAt: time.Now(),
	}
}

func TestEvaluateWithoutScriptAppliesTypeDefaultAndCachesTheAbsence(t *testing.T) {
	store := &stubStore{scriptErr: pgx.ErrNoRows}
	runtime, err := New(Options{Engine: newEngine(t), Store: store})
	require.NoError(t, err)
	listener := Listener{ID: uuid.New(), TenantID: uuid.New()}

	for _, listenerType := range []string{mailfacts.ListenerMTA, mailfacts.ListenerMTA} {
		outcome, err := runtime.Evaluate(context.Background(), listener, Input{Facts: facts(listenerType)})
		require.NoError(t, err)
		assert.True(t, outcome.DefaultApplied)
		assert.Equal(t, policy.KindDrop, outcome.Terminal.Kind)
	}
	assert.Equal(t, 1, store.scriptLookups, "a missing script is cached like a published one")
}

func TestEvaluateStoreFailureIsAnInfrastructureFault(t *testing.T) {
	runtime, err := New(Options{Engine: newEngine(t), Store: &stubStore{scriptErr: errors.New("db down")}})
	require.NoError(t, err)
	_, err = runtime.Evaluate(context.Background(), Listener{ID: uuid.New(), TenantID: uuid.New()}, Input{Facts: facts(mailfacts.ListenerSubmission)})
	require.Error(t, err, "the caller answers 451 rather than guessing a route")
}

func TestEvaluateRunsThePublishedRevision(t *testing.T) {
	engine := newEngine(t)
	report, err := policy.Validate(context.Background(), engine, `local deps = { relay = { "hub" } }
function handle(mail, corbie)
  corbie.log("routing " .. mail.envelope.rcpt)
  return corbie.relay:smtp{ ref = "hub" }
end`, mailfacts.ListenerMTA, nil)
	require.NoError(t, err)
	require.True(t, report.Valid())
	dependencies, err := json.Marshal(report.Dependencies)
	require.NoError(t, err)
	listener := Listener{ID: uuid.New(), TenantID: uuid.New()}
	revisionID := uuid.New()
	store := &stubStore{script: db.GetActiveListenerScriptRow{ID: revisionID, ListenerID: listener.ID, Revision: 3, Bytecode: report.Bytecode, Dependencies: dependencies}}
	runtime, err := New(Options{Engine: engine, Store: store})
	require.NoError(t, err)

	outcome, err := runtime.Evaluate(context.Background(), listener, Input{Facts: facts(mailfacts.ListenerMTA)})
	require.NoError(t, err)
	assert.Equal(t, policy.KindRelaySMTP, outcome.Terminal.Kind)
	assert.False(t, outcome.DefaultApplied)

	decision := RoutingDecisionProto(outcome, events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY)
	require.NotNil(t, decision.ScriptRevisionId)
	assert.Equal(t, revisionID.String(), decision.GetScriptRevisionId())
	assert.EqualValues(t, 3, decision.GetScriptRevision())
	assert.Equal(t, []string{"routing b@example.org"}, decision.GetLog())
	assert.False(t, decision.GetUsedListenerDefault())
}

func TestEvaluateUndecodableDependenciesAreAnInfrastructureFault(t *testing.T) {
	store := &stubStore{script: db.GetActiveListenerScriptRow{ID: uuid.New(), Dependencies: []byte(`not json`)}}
	runtime, err := New(Options{Engine: newEngine(t), Store: store})
	require.NoError(t, err)
	_, err = runtime.Evaluate(context.Background(), Listener{ID: uuid.New(), TenantID: uuid.New()}, Input{Facts: facts(mailfacts.ListenerMTA)})
	require.ErrorIs(t, err, policy.ErrDependencyUnresolved)
}

func TestTenantSlugIsCached(t *testing.T) {
	store := &stubStore{}
	runtime, err := New(Options{Engine: newEngine(t), Store: store})
	require.NoError(t, err)
	tenantID := uuid.New()
	for range 2 {
		slug, err := runtime.TenantSlug(context.Background(), tenantID)
		require.NoError(t, err)
		assert.Equal(t, "acme", slug)
	}
	assert.Equal(t, 1, store.tenantLookups)
}

func TestEndpointResolverRefusesUnusableEndpoints(t *testing.T) {
	active := db.WebhookEndpoint{ID: uuid.New(), WebhookRef: "risk", TargetUrl: "https://risk.example/score", SigningKid: "row-kid", VaultPath: "v", IsActive: true}
	tests := []struct {
		name     string
		endpoint db.WebhookEndpoint
		secrets  EndpointSecrets
	}{
		{name: "no secret store", endpoint: active},
		{name: "inactive", endpoint: db.WebhookEndpoint{WebhookRef: "risk"}, secrets: stubSecrets{secret: secretstore.WebhookEndpointSecret{SigningSecret: "s"}}},
		{name: "empty secret", endpoint: active, secrets: stubSecrets{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolver := endpointResolver{store: &stubStore{endpoint: tt.endpoint}, secrets: tt.secrets}
			_, err := resolver.ResolveEndpoint(context.Background(), uuid.New(), "risk")
			require.ErrorIs(t, err, httpcall.ErrEndpointUnavailable)
		})
	}

	resolver := endpointResolver{store: &stubStore{endpoint: active}, secrets: stubSecrets{secret: secretstore.WebhookEndpointSecret{SigningSecret: "secret"}}}
	endpoint, err := resolver.ResolveEndpoint(context.Background(), uuid.New(), "risk")
	require.NoError(t, err)
	assert.Equal(t, "row-kid", endpoint.SigningKID, "the row's kid applies when the secret names none")
	assert.Equal(t, active.TargetUrl, endpoint.URL)
	assert.Empty(t, endpoint.CredentialHeader, "an endpoint without a credential is signed")
}

func TestEndpointResolverLoadsTheCredential(t *testing.T) {
	header, ref := "Authorization", "tenants/t/resources/webhook-endpoints/e/credentials/v#v=1"
	row := db.WebhookEndpoint{ID: uuid.New(), WebhookRef: "jev", TargetUrl: "https://api.typesafe.ai/v1/systemone", SigningKid: "kid", VaultPath: "v", IsActive: true,
		CredentialHeader: &header, CredentialVaultPath: &ref}
	secrets := stubSecrets{secret: secretstore.WebhookEndpointSecret{SigningSecret: "secret"}, credentials: map[string]string{ref: "Bearer sk-123"}}

	endpoint, err := endpointResolver{store: &stubStore{endpoint: row}, secrets: secrets}.ResolveEndpoint(context.Background(), uuid.New(), "jev")
	require.NoError(t, err)
	assert.Equal(t, "Authorization", endpoint.CredentialHeader)
	assert.Equal(t, "Bearer sk-123", endpoint.CredentialValue)

	// A credential that cannot be read must not silently fall back to an
	// unauthenticated, signed call.
	secrets.credentials = nil
	_, err = endpointResolver{store: &stubStore{endpoint: row}, secrets: secrets}.ResolveEndpoint(context.Background(), uuid.New(), "jev")
	require.Error(t, err)
}

func TestRoutingDecisionProtoCarriesFaultsAndSkips(t *testing.T) {
	assert.Equal(t, &events.RoutingDecision{TerminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_DROP},
		RoutingDecisionProto(nil, events.TerminalActionType_TERMINAL_ACTION_TYPE_DROP))

	decision := RoutingDecisionProto(&policy.Outcome{
		DefaultApplied: true,
		Fault:          &policy.Fault{Reason: "runtime_error", Message: "boom", Line: 4},
		Skipped:        []policy.SkippedIntent{{Intent: policy.Intent{Kind: policy.KindForwardSMTP, Ref: "gone"}, Reason: "destination unverified"}},
		HTTPCalls:      []policy.HTTPCallRecord{{Endpoint: "hook", Status: 200, DurationMS: 12, TimeoutMS: 800}},
	}, events.TerminalActionType_TERMINAL_ACTION_TYPE_DROP)
	assert.True(t, decision.GetUsedListenerDefault())
	assert.Equal(t, "runtime_error", decision.GetFault().GetReason())
	assert.EqualValues(t, 4, decision.GetFault().GetLine())
	require.Len(t, decision.GetSkipped(), 1)
	assert.Equal(t, "gone", decision.GetSkipped()[0].GetIntent().GetRef())
	require.Len(t, decision.GetHttpCalls(), 1)
	assert.EqualValues(t, 800, decision.GetHttpCalls()[0].GetTimeoutMs())
}
