package routingscript

import (
	"context"
	"log/slog"
	"testing"
	stduuid "uuid"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/policy"
)

func testHandler(t *testing.T, svc *Service) *Handler {
	t.Helper()
	problems, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	return NewHandler(svc, problems)
}

func tenantContext(t *testing.T) context.Context {
	t.Helper()
	return tenant.WithTenant(context.Background(), testTenant())
}

func TestGetListenerScriptHandlerMapsAMissingListener(t *testing.T) {
	handler := testHandler(t, &Service{store: &fakeStore{listenerErr: errNoRows}})

	res, err := handler.GetListenerScript(tenantContext(t), gen.GetListenerScriptParams{ListenerID: stduuid.UUID(uuid.New())})
	require.NoError(t, err)
	problem, ok := res.(*gen.NotFoundHeaders)
	require.Truef(t, ok, "response = %T", res)
	assert.Equal(t, "listener_not_found", problem.Response.Code)
}

func TestGetListenerScriptHandlerRendersThePublishedRevision(t *testing.T) {
	listener := testListener(mailfacts.ListenerSubmission)
	revision := storedRevision(t, listener, 2, statusPublished, "source", []byte{1}, policy.Dependencies{})
	listener.ActiveScriptRevisionID = pgtype.UUID{Bytes: revision.ID, Valid: true}
	handler := testHandler(t, &Service{store: &fakeStore{listener: listener, active: revision}})

	res, err := handler.GetListenerScript(tenantContext(t), gen.GetListenerScriptParams{ListenerID: stduuid.UUID(listener.ID)})
	require.NoError(t, err)
	ok, isOK := res.(*gen.ListenerScriptHeaders)
	require.Truef(t, isOK, "response = %T", res)
	require.True(t, ok.Response.Published.IsSet())
	assert.EqualValues(t, 2, ok.Response.Published.Value.Revision)
}

func TestBodyAccessHandlerMapsTheListenerTypeRefusal(t *testing.T) {
	listener := testListener(mailfacts.ListenerSubmission)
	handler := testHandler(t, &Service{store: &fakeStore{listener: listener}})

	res, err := handler.UpdateListenerScriptBodyAccess(tenantContext(t),
		&gen.UpdateListenerScriptBodyAccessRequest{Enabled: true},
		gen.UpdateListenerScriptBodyAccessParams{ListenerID: stduuid.UUID(listener.ID)})
	require.NoError(t, err)
	problem, ok := res.(*gen.UnprocessableContentHeaders)
	require.Truef(t, ok, "response = %T", res)
	assert.Equal(t, "validation_failed", problem.Response.Code)
}

func TestCreateListenerScriptHandlerRefusesAnUnresolvedPrincipal(t *testing.T) {
	handler := testHandler(t, &Service{store: &fakeStore{listener: testListener(mailfacts.ListenerMTA)}})

	res, err := handler.CreateListenerScriptRevision(tenantContext(t),
		&gen.CreateScriptRevisionRequest{Source: "function handle(mail, corbie)\nend"},
		gen.CreateListenerScriptRevisionParams{ListenerID: stduuid.UUID(uuid.New())})
	require.NoError(t, err)
	_, ok := res.(*gen.InternalServerErrorHeaders)
	require.Truef(t, ok, "response = %T", res)
}

func TestSimulateListenerScriptHandlerRunsTheRevision(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerSubmission)
	source := `function handle(mail, corbie)
  corbie.header:set("X-Sim", "1")
end`
	report, err := policy.Validate(context.Background(), engine, source, listener.ListenerType, nil)
	require.NoError(t, err)
	row := storedRevision(t, listener, 1, statusDraft, source, report.Bytecode, report.Dependencies)
	handler := testHandler(t, &Service{store: &fakeStore{listener: listener, revision: row}, engine: engine})
	ctx := identity.WithPrincipal(tenantContext(t), activationActor())

	req := &gen.SimulateScriptRevisionRequest{
		Fixture: gen.NewOptSimulationFixture(gen.SimulationFixture{
			MailFrom:  gen.NewOptString("sender@partner.example"),
			TLSActive: gen.NewOptBool(false),
		}),
		HTTPStubs: []gen.SimulationHTTPStub{{Endpoint: "hook", Status: gen.NewOptInt32(201)}},
		RecipientSets: gen.NewOptSimulateScriptRevisionRequestRecipientSets(map[string][]string{
			"vip": {"recipient@example.net"},
		}),
	}
	res, err := handler.SimulateListenerScriptRevision(ctx, req,
		gen.SimulateListenerScriptRevisionParams{ListenerID: stduuid.UUID(listener.ID), Revision: 1})
	require.NoError(t, err)
	result, ok := res.(*gen.ScriptSimulationResultHeaders)
	require.Truef(t, ok, "response = %T", res)
	assert.EqualValues(t, 1, result.Response.Revision)
	require.Len(t, result.Response.Intents, 1)
	assert.Equal(t, gen.ScriptIntentKindHeaderSet, result.Response.Intents[0].Kind)
}
