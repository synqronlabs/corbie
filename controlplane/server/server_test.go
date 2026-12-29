// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zitadel/oidc/v3/pkg/op"

	"corbie.sh/bus"
	"corbie.sh/controlplane/analytics"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/apitoken"
	"corbie.sh/controlplane/audit"
	"corbie.sh/controlplane/autoreply"
	"corbie.sh/controlplane/connectedapp"
	"corbie.sh/controlplane/credential"
	"corbie.sh/controlplane/deliverability"
	"corbie.sh/controlplane/domain"
	"corbie.sh/controlplane/forwarding"
	"corbie.sh/controlplane/inboundroute"
	"corbie.sh/controlplane/invite"
	"corbie.sh/controlplane/ippool"
	"corbie.sh/controlplane/listener"
	"corbie.sh/controlplane/me"
	"corbie.sh/controlplane/member"
	"corbie.sh/controlplane/quota"
	"corbie.sh/controlplane/ratelimit"
	"corbie.sh/controlplane/recipientset"
	"corbie.sh/controlplane/relay"
	"corbie.sh/controlplane/routingscript"
	"corbie.sh/controlplane/storage"
	"corbie.sh/controlplane/suppression"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/controlplane/webhook"
	"corbie.sh/controlplane/webhooksub"
	"corbie.sh/dns"
	"corbie.sh/identity/signin"
	"corbie.sh/routing/luabox"
	db "corbie.sh/store/postgres/gen"
)

const listenerID = "0190f8a2-0000-7000-8000-000000000001"

// holds is a HoldReader over a fixed set of held slugs.
type holds struct {
	held map[string]bool
	err  error
	read []string
}

func (h *holds) TenantAccessHeldBySlug(_ context.Context, slug string) (bool, error) {
	h.read = append(h.read, slug)
	return h.held[slug], h.err
}

// workspaces is a tenant.Store over fixed workspaces: acme and other are active, gone is closed.
type workspaces struct {
	rows   map[string]db.Tenant
	holds  map[uuid.UUID]db.GetTenantHoldsRow
	looked []string
}

func newWorkspaces() *workspaces {
	w := &workspaces{rows: map[string]db.Tenant{}, holds: map[uuid.UUID]db.GetTenantHoldsRow{}}
	for i, slug := range []string{"acme", "other", "gone"} {
		row := db.Tenant{ID: uuid.UUID{byte(i + 1)}, Slug: slug, Status: "active"}
		if slug == "gone" {
			row.Status = "closing"
			row.ClosingAt = pgtype.Timestamptz{Time: time.Unix(1_800_000_000, 0), Valid: true}
		}
		w.rows[slug] = row
	}
	return w
}

func (w *workspaces) GetTenantBySlug(_ context.Context, slug string) (db.Tenant, error) {
	w.looked = append(w.looked, slug)
	row, ok := w.rows[slug]
	if !ok {
		return db.Tenant{}, pgx.ErrNoRows
	}
	return row, nil
}

func (w *workspaces) ListTenantsPage(context.Context, db.ListTenantsPageParams) ([]db.ListTenantsPageRow, error) {
	return nil, nil
}

func (w *workspaces) CreateTenant(context.Context, string) (db.Tenant, error) {
	return db.Tenant{}, errors.New("not used")
}

func (w *workspaces) GetTenantHolds(_ context.Context, tenantID uuid.UUID) (db.GetTenantHoldsRow, error) {
	return w.holds[tenantID], nil
}

func (w *workspaces) ListTenantHolds(context.Context, uuid.UUID) ([]db.TenantHold, error) {
	return nil, nil
}

// noTx and noBucket refuse: the server's tests change no workspace.
type noTx struct{}

func (noTx) RunInTx(context.Context, func(db.Querier) error) error { return errors.New("not used") }

type noBucket struct{}

func (noBucket) Put(context.Context, string, []byte) (uint64, error) {
	return 0, errors.New("not used")
}

func (noBucket) Delete(context.Context, string, ...jetstream.KVDeleteOpt) error {
	return errors.New("not used")
}

func newTenants(t *testing.T, w *workspaces) *tenant.Service {
	t.Helper()
	svc, err := tenant.NewService(tenant.Options{Store: w, Tx: noTx{}, Bucket: noBucket{}, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	return svc
}

// newDomains is a domain service the server's tests never call: its dependencies are nil
// interfaces, so any call would panic.
func newDomains(t *testing.T) *domain.Service {
	t.Helper()
	svc, err := domain.NewService(domain.Options{
		Store: struct{ domain.Store }{}, Tx: noTx{}, Keys: struct{ domain.KeyStore }{}, DNS: struct{ domain.DNSStore }{},
		Publisher: struct{ bus.Publisher }{}, Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	return svc
}

func newAnalytics(t *testing.T) *analytics.Service {
	t.Helper()
	svc, err := analytics.NewService(analytics.Options{
		Listeners: struct{ analytics.ListenerReader }{}, Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	return svc
}

func newIPPools(t *testing.T) *ippool.Service {
	t.Helper()
	svc, err := ippool.NewService(ippool.Options{Store: struct{ ippool.Store }{}, Tx: noTx{}})
	require.NoError(t, err)
	return svc
}

func newEdgeAgents(t *testing.T) *ippool.AgentService {
	t.Helper()
	svc, err := ippool.NewAgentService(ippool.AgentOptions{
		Store: struct{ ippool.AgentStore }{}, Configs: struct{ ippool.ConfigPublisher }{},
		Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	return svc
}

func newRoutingScripts(t *testing.T) *routingscript.Service {
	t.Helper()
	engine, err := luabox.NewEngine(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Close(context.Background()) })
	svc, err := routingscript.NewService(routingscript.Options{Store: struct{ routingscript.Store }{}, Tx: noTx{}, Engine: engine})
	require.NoError(t, err)
	return svc
}

func newQuotas(t *testing.T) *quota.Service {
	t.Helper()
	svc, err := quota.NewService(quota.Options{Store: struct{ quota.Store }{}, Tx: noTx{}})
	require.NoError(t, err)
	return svc
}

func newRateLimits(t *testing.T) *ratelimit.Service {
	t.Helper()
	svc, err := ratelimit.NewService(ratelimit.Options{Store: struct{ ratelimit.Store }{}})
	require.NoError(t, err)
	return svc
}

func newAudit(t *testing.T) *audit.Service {
	t.Helper()
	svc, err := audit.NewService(audit.Options{Store: struct{ audit.Store }{}})
	require.NoError(t, err)
	return svc
}

func newForwarding(t *testing.T) *forwarding.Service {
	t.Helper()
	svc, err := forwarding.NewService(forwarding.Options{Store: struct{ forwarding.Store }{}, Tx: noTx{}})
	require.NoError(t, err)
	return svc
}

func newStorage(t *testing.T) *storage.Service {
	t.Helper()
	svc, err := storage.NewService(storage.Options{
		Store: struct{ storage.Store }{}, Tx: noTx{}, Secrets: struct{ storage.SecretStore }{},
		Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	return svc
}

func newWebhooks(t *testing.T) *webhook.Service {
	t.Helper()
	svc, err := webhook.NewService(webhook.Options{
		Store: struct{ webhook.Store }{}, Tx: noTx{}, Secrets: struct{ webhook.SecretStore }{},
		Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	return svc
}

func newSMTPRelays(t *testing.T) *relay.Service {
	t.Helper()
	svc, err := relay.NewService(relay.Options{
		Store: struct{ relay.Store }{}, Tx: noTx{}, Secrets: struct{ relay.SecretStore }{},
		Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	return svc
}

func newRecipientSets(t *testing.T) *recipientset.Service {
	t.Helper()
	svc, err := recipientset.NewService(recipientset.Options{Store: struct{ recipientset.Store }{}, Tx: noTx{}})
	require.NoError(t, err)
	return svc
}

func newSuppressions(t *testing.T) *suppression.Service {
	t.Helper()
	svc, err := suppression.NewService(suppression.Options{Store: struct{ suppression.Store }{}, Tx: noTx{}})
	require.NoError(t, err)
	return svc
}

func newInboundRoutes(t *testing.T) *inboundroute.Service {
	t.Helper()
	svc, err := inboundroute.NewService(inboundroute.Options{
		Store: struct{ inboundroute.Store }{}, Tx: noTx{},
		DNSConfig: dns.DomainDNSConfig{InboundSMTPHostname: "mail.example.com"},
	})
	require.NoError(t, err)
	return svc
}

func newCredentials(t *testing.T) *credential.Service {
	t.Helper()
	svc, err := credential.NewService(credential.Options{Store: struct{ credential.Store }{}, Tx: noTx{}})
	require.NoError(t, err)
	return svc
}

func newWebhookSubscriptions(t *testing.T) *webhooksub.Service {
	t.Helper()
	svc, err := webhooksub.NewService(webhooksub.Options{
		Store: struct{ webhooksub.Store }{}, Tx: noTx{}, Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	return svc
}

func newAutoReply(t *testing.T) *autoreply.Service {
	t.Helper()
	svc, err := autoreply.NewService(struct{ autoreply.Store }{}, noTx{})
	require.NoError(t, err)
	return svc
}

func newDeliverability(t *testing.T) *deliverability.Service {
	t.Helper()
	svc, err := deliverability.NewService(deliverability.Options{Store: struct{ deliverability.Store }{}})
	require.NoError(t, err)
	return svc
}

func newListeners(t *testing.T) *listener.Service {
	t.Helper()
	svc, err := listener.NewService(listener.Options{Store: struct{ listener.Store }{}, Tx: noTx{}, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	return svc
}

// identityOptions fills in the identity resources with dependencies the server's tests never call:
// nil interfaces, so a call would panic. Sign-in offers no provider.
func identityOptions(t *testing.T, opts Options) Options {
	t.Helper()
	var err error
	opts.Members, err = member.NewService(member.Options{Store: struct{ member.Store }{}, Tx: noTx{}})
	require.NoError(t, err)
	opts.Invites, err = invite.NewService(invite.Options{Store: struct{ invite.Store }{}, Tx: noTx{}})
	require.NoError(t, err)
	opts.APITokens, err = apitoken.NewService(apitoken.Options{Store: struct{ apitoken.Store }{}, Tx: noTx{}})
	require.NoError(t, err)
	opts.Me, err = me.NewService(me.Options{Store: struct{ me.Store }{}, Tx: noTx{}})
	require.NoError(t, err)
	opts.SignIn, err = signin.NewFlow(nil, []string{"https://app.example.com/"}, struct{ signin.Store }{},
		struct{ signin.Users }{}, struct{ signin.Sessions }{}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	opts.ConnectedApps, err = connectedapp.NewService(connectedapp.Options{Store: struct{ connectedapp.Store }{}, Tx: noTx{}, Crypto: op.NewAES256GCMCrypto([32]byte{}, "test")})
	require.NoError(t, err)
	return opts
}

// acceptAll stands in for identity, which T20 builds: every bearer token is valid.
type acceptAll struct{}

func (acceptAll) HandleBearerAuth(ctx context.Context, _ gen.OperationName, _ gen.BearerAuth) (context.Context, error) {
	return ctx, nil
}

func newTestHandler(t *testing.T, h *holds, security gen.SecurityHandler, mounts ...Mount) http.Handler {
	t.Helper()
	return newTestHandlerWith(t, newWorkspaces(), h, security, mounts...)
}

func testOptions(t *testing.T, w *workspaces, h *holds, security gen.SecurityHandler, mounts ...Mount) Options {
	t.Helper()
	return identityOptions(t, Options{
		Logger: slog.New(slog.DiscardHandler), Holds: h, Tenants: newTenants(t, w), Domains: newDomains(t),
		Listeners: newListeners(t), Deliverability: newDeliverability(t), AutoReply: newAutoReply(t),
		Credentials: newCredentials(t), WebhookSubscriptions: newWebhookSubscriptions(t),
		InboundRoutes: newInboundRoutes(t), Suppressions: newSuppressions(t),
		RecipientSets: newRecipientSets(t), SMTPRelays: newSMTPRelays(t), Webhooks: newWebhooks(t),
		Storage: newStorage(t), Forwarding: newForwarding(t), Audit: newAudit(t),
		RateLimits: newRateLimits(t), Quotas: newQuotas(t), RoutingScripts: newRoutingScripts(t),
		IPPools: newIPPools(t), EdgeAgents: newEdgeAgents(t), Analytics: newAnalytics(t), Security: security, Mounts: mounts,
	})
}

func newTestHandlerWith(t *testing.T, w *workspaces, h *holds, security gen.SecurityHandler, mounts ...Mount) http.Handler {
	t.Helper()
	handler, err := New(testOptions(t, w, h, security, mounts...))
	require.NoError(t, err)
	return handler
}

// TestComposeEmbedsEveryResource fails when a resource is added to Options but not to compose,
// which would leave its operations answering not_implemented.
func TestComposeEmbedsEveryResource(t *testing.T) {
	opts := testOptions(t, newWorkspaces(), &holds{}, acceptAll{})
	problems, err := api.NewErrors(slog.New(slog.DiscardHandler), resourceErrors...)
	require.NoError(t, err)
	composed, err := compose(opts, problems)
	require.NoError(t, err)
	value := reflect.ValueOf(composed)
	for i := range value.NumField() {
		field := value.Field(i)
		if field.Kind() == reflect.Pointer && field.IsNil() {
			t.Errorf("compose left %s nil", value.Type().Field(i).Name)
		}
	}
}

// serve sends one request with a bearer token and returns the status and the problem code, if any.
func serve(t *testing.T, handler http.Handler, method, target, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/problem+json") {
		return rec.Code, ""
	}
	var problem gen.Problem
	require.NoError(t, problem.UnmarshalJSON(rec.Body.Bytes()), rec.Body.String())
	return rec.Code, problem.Code
}

func TestNewRequiresItsDependencies(t *testing.T) {
	logger, tenants, domains := slog.New(slog.DiscardHandler), newTenants(t, newWorkspaces()), newDomains(t)
	_, err := New(Options{Holds: &holds{}, Tenants: tenants, Domains: domains})
	require.Error(t, err)
	_, err = New(Options{Logger: logger, Tenants: tenants, Domains: domains})
	require.Error(t, err)
	_, err = New(Options{Logger: logger, Holds: &holds{}, Domains: domains})
	require.Error(t, err)
	_, err = New(Options{Logger: logger, Holds: &holds{}, Tenants: tenants})
	require.Error(t, err)
	_, err = New(Options{Logger: logger, Holds: &holds{}, Tenants: tenants, Domains: domains})
	require.Error(t, err, "the identity resources are required")
	_, err = New(identityOptions(t, Options{Logger: logger, Holds: &holds{}, Tenants: tenants, Domains: domains, Mounts: []Mount{{Pattern: "/hosted/"}}}))
	require.Error(t, err)
}

func TestProbesAnswer(t *testing.T) {
	handler := newTestHandler(t, &holds{}, nil)
	status, _ := serve(t, handler, http.MethodGet, "/healthz", "")
	assert.Equal(t, http.StatusOK, status)
	status, _ = serve(t, handler, http.MethodGet, "/readyz", "")
	assert.Equal(t, http.StatusOK, status)
}

func TestWithoutIdentityEveryAuthenticatedOperationIsRefused(t *testing.T) {
	h, w := &holds{held: map[string]bool{"acme": true}}, newWorkspaces()
	handler := newTestHandlerWith(t, w, h, nil)

	status, code := serve(t, handler, http.MethodGet, "/v1/tenants/acme/listeners", "")
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, "authentication_required", code)

	status, code = serve(t, handler, http.MethodDelete, "/v1/tenants/acme/listeners/"+listenerID, "")
	assert.Equal(t, http.StatusUnauthorized, status, "authentication comes before the hold check")
	assert.Equal(t, "authentication_required", code)
	assert.Empty(t, h.read, "an unauthenticated caller learns nothing about a workspace's holds")
	assert.Empty(t, w.looked, "nor whether the workspace exists")
}

func TestAPublicOperationNeedsNoToken(t *testing.T) {
	handler := newTestHandler(t, &holds{}, nil)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/auth/providers", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, "[]", rec.Body.String())

	status, code := serve(t, handler, http.MethodGet, "/v1/me", "")
	assert.Equal(t, http.StatusUnauthorized, status, "everything else still needs a credential")
	assert.Equal(t, "authentication_required", code)
}

func TestAWorkspaceIsResolvedBeforeItsOperation(t *testing.T) {
	h := &holds{}
	handler := newTestHandler(t, h, acceptAll{})

	status, code := serve(t, handler, http.MethodGet, "/v1/tenants/nobody/listeners", "")
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "tenant_not_found", code)
	assert.Empty(t, h.read, "an unknown workspace is not checked for holds")

	status, code = serve(t, handler, http.MethodDelete, "/v1/tenants/gone/listeners/"+listenerID, "")
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "tenant_closed", code)

	status, _ = serve(t, handler, http.MethodGet, "/v1/tenants/gone/listeners", "")
	assert.Equal(t, http.StatusInternalServerError, status, "a closed workspace keeps its reads")

	status, _ = serve(t, handler, http.MethodGet, "/v1/tenants/gone", "")
	assert.Equal(t, http.StatusOK, status, "the resolved workspace reaches getTenant")
}

func TestAPlatformAdministratorReadsAHeldWorkspace(t *testing.T) {
	w := newWorkspaces()
	acme := w.rows["acme"]
	w.holds[acme.ID] = db.GetTenantHoldsRow{Access: true, Outbound: true}
	handler := newTestHandlerWith(t, w, &holds{held: map[string]bool{"acme": true}}, acceptAll{})

	status, _ := serve(t, handler, http.MethodGet, "/v1/platform/tenants/acme", "")
	assert.Equal(t, http.StatusOK, status, "the platform read is not blocked by an access hold")
	status, code := serve(t, handler, http.MethodGet, "/v1/platform/tenants/missing", "")
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "tenant_not_found", code)
}

func TestAnInvalidListSearchIsABadRequest(t *testing.T) {
	handler := newTestHandler(t, &holds{}, acceptAll{})
	status, code := serve(t, handler, http.MethodGet, "/v1/tenants/acme/listeners?q=ab", "")
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_request", code)
}

func TestAHeldWorkspaceRefusesWritesAndKeepsReads(t *testing.T) {
	h := &holds{held: map[string]bool{"acme": true}}
	handler := newTestHandler(t, h, acceptAll{})

	status, code := serve(t, handler, http.MethodDelete, "/v1/tenants/acme/listeners/"+listenerID, "")
	assert.Equal(t, http.StatusLocked, status)
	assert.Equal(t, "tenant_held", code)

	status, code = serve(t, handler, http.MethodGet, "/v1/tenants/acme/listeners", "")
	assert.Equal(t, http.StatusInternalServerError, status, "a read reaches the operation")
	assert.Equal(t, "internal_error", code)

	status, _ = serve(t, handler, http.MethodDelete, "/v1/platform/tenants/acme/guardrail-overrides", "")
	assert.Equal(t, http.StatusInternalServerError, status, "a platform operation is not held, so an operator can act")

	status, _ = serve(t, handler, http.MethodDelete, "/v1/tenants/other/listeners/"+listenerID, "")
	assert.Equal(t, http.StatusInternalServerError, status, "another workspace's write reaches the operation")
}

func TestAnUnreadableHoldFailsClosed(t *testing.T) {
	handler := newTestHandler(t, &holds{err: errors.New("connection refused")}, acceptAll{})
	status, code := serve(t, handler, http.MethodDelete, "/v1/tenants/acme/listeners/"+listenerID, "")
	assert.Equal(t, http.StatusServiceUnavailable, status)
	assert.Equal(t, "hold_check_unavailable", code)
}

func TestAMountHasItsOwnChain(t *testing.T) {
	h := &holds{held: map[string]bool{"acme": true}}
	hosted := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	panics := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })
	handler := newTestHandler(t, h, acceptAll{},
		Mount{Pattern: "/cloud/v1/tenants/{slug}/hosted", Handler: hosted},
		Mount{Pattern: "/cloud/v1/panics", Handler: panics})

	status, _ := serve(t, handler, http.MethodPost, "/cloud/v1/tenants/acme/hosted", "")
	assert.Equal(t, http.StatusNoContent, status, "a held workspace can still reach a mounted route")
	assert.Empty(t, h.read)

	status, code := serve(t, handler, http.MethodPost, "/cloud/v1/panics", "")
	assert.Equal(t, http.StatusInternalServerError, status, "a panic becomes a problem, not a dropped connection")
	assert.Equal(t, "internal_error", code)
}

func TestWritesAreBoundedAndUnknownRoutesAreProblems(t *testing.T) {
	handler := newTestHandler(t, &holds{}, acceptAll{})

	status, code := serve(t, handler, http.MethodPost, "/v1/tenants/acme/listeners", `{"domain_name":"`+strings.Repeat("a", 3<<20)+`"}`)
	assert.Equal(t, http.StatusRequestEntityTooLarge, status)
	assert.Equal(t, "request_too_large", code)

	status, code = serve(t, handler, http.MethodGet, "/v1/nothing-here", "")
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "route_not_found", code)
}

// ogen names each Handler method after its operationId with the first letter raised, so the
// generated interface lists every operation the server routes.
func TestEveryGeneratedOperationHasAPolicy(t *testing.T) {
	handlerType := reflect.TypeFor[gen.Handler]()
	require.Positive(t, handlerType.NumMethod())
	operations := make(map[string]bool, handlerType.NumMethod())
	for i := range handlerType.NumMethod() {
		name := handlerType.Method(i).Name
		operations[strings.ToLower(name[:1])+name[1:]] = true
	}
	for operationID := range operations {
		_, ok := gen.OperationPolicies[operationID]
		assert.True(t, ok, "operation %s has no policy", operationID)
	}
	for operationID := range gen.OperationPolicies {
		assert.True(t, operations[operationID], "policy %s names no generated operation", operationID)
	}
}
