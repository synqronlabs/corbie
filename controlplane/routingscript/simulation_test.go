// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"encoding/json"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

// The simulator synthesizes the same content facts an MTA listener with body access sees, so a
// classifier script can be tested before it is published.
func TestSimulationFactsSynthesizeContent(t *testing.T) {
	fixture := SimulationFixture{
		BodyHTML: `<p>Hi</p><a href="https://evil.example.net">bank.example.com</a>`,
		Attachments: []SimulationAttachment{
			{Filename: "a.PDF", ContentType: "Application/PDF", SizeBytes: 42},
		},
	}
	listener := db.Listener{ID: uuid.New(), ListenerType: "mta", ScriptBodyAccess: true}
	facts, err := simulationFacts(listener, "acme", fixture)
	require.NoError(t, err)
	require.NotNil(t, facts.Content)

	text, truncated, ok := facts.Content.Text(100)
	require.True(t, ok)
	assert.False(t, truncated)
	assert.Equal(t, "Hi\nbank.example.com", text)
	require.Len(t, facts.Content.Attachments().Items, 1)
	assert.Equal(t, "application/pdf", facts.Content.Attachments().Items[0].ContentType)
	assert.Equal(t, int64(42), facts.Content.Attachments().Items[0].SizeBytes)
	assert.Len(t, facts.Content.Links().Mismatched, 1)

	listener.ScriptBodyAccess = false
	facts, err = simulationFacts(listener, "acme", fixture)
	require.NoError(t, err)
	assert.Nil(t, facts.Content, "content facts require body access, as in production")
}

// Omitted fixture fields take the neutral defaults a script can be reasoned about.
func TestSimulationFactsApplyNeutralDefaults(t *testing.T) {
	listener := db.Listener{ID: uuid.New(), ListenerType: mailfacts.ListenerMTA, StreamType: "transactional"}
	facts, err := simulationFacts(listener, "acme", SimulationFixture{})
	require.NoError(t, err)

	assert.Equal(t, "sender@example.com", facts.MailFrom)
	assert.Equal(t, []string{"recipient@example.net"}, facts.RcptTo)
	assert.Equal(t, "recipient@example.net", facts.Rcpt)
	assert.Equal(t, "recipient", facts.RouteLocalPart)
	assert.Equal(t, "example.net", facts.RouteDomain)
	assert.Equal(t, "192.0.2.10", facts.Session.RemoteAddr)
	assert.True(t, facts.Session.TLSActive)
	assert.True(t, facts.BodyKnown)
	require.NotNil(t, facts.Auth)
	assert.Equal(t, "none", facts.Auth.SPF.Status)
	require.NotNil(t, facts.Verdicts)
	assert.True(t, facts.Verdicts.IsSkipped)
}

// An MTA simulation keeps every fixture recipient in rcpt_to and recipient_count while rcpt is
// the one recipient being evaluated, matching the facts a live listener produces.
func TestSimulationFactsKeepAllMTARecipients(t *testing.T) {
	listener := db.Listener{ID: uuid.New(), ListenerType: mailfacts.ListenerMTA, StreamType: "transactional"}
	facts, err := simulationFacts(listener, "acme", SimulationFixture{
		RcptTo: []string{"first@example.test", "second@example.test"},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"first@example.test", "second@example.test"}, facts.RcptTo)
	assert.Equal(t, "first@example.test", facts.Rcpt)
	assert.Equal(t, "first", facts.RouteLocalPart)
	assert.Equal(t, "example.test", facts.RouteDomain)
	message, ok := facts.Lookup("message")
	require.True(t, ok)
	assert.Equal(t, 2, message.(map[string]any)["recipient_count"])
}

// A submission listener has no auth, verdicts, or body content, exactly as in production, but
// it has the size facts, because submission spools the body before routing too.
func TestSimulationFactsLeaveSubmissionWithoutMTAFacts(t *testing.T) {
	listener := db.Listener{ID: uuid.New(), ListenerType: mailfacts.ListenerSubmission}
	facts, err := simulationFacts(listener, "acme", SimulationFixture{
		RcptTo: []string{"a@example.test", "b@example.test"}, BodyText: "ignored",
	})
	require.NoError(t, err)

	assert.Len(t, facts.RcptTo, 2)
	assert.Empty(t, facts.Rcpt)
	assert.Nil(t, facts.Auth)
	assert.Nil(t, facts.Verdicts)
	assert.Nil(t, facts.Content)
	assert.True(t, facts.BodyKnown)
	assert.Equal(t, int64(len("ignored")), facts.BodyBytes)
	assert.Equal(t, facts.HeaderBytes+facts.BodyBytes, facts.SizeBytes)
}

func TestSimulationFactsRefuseHeaderLineBreaks(t *testing.T) {
	listener := db.Listener{ID: uuid.New(), ListenerType: mailfacts.ListenerMTA}
	_, err := simulationFacts(listener, "acme", SimulationFixture{
		Headers: []SimulationHeader{{Name: "Subject", Value: "hello\r\nBcc: victim@example.test"}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must not contain line breaks")
}

func TestSimulationFactsApplyAuthAndVerdictOverrides(t *testing.T) {
	listener := db.Listener{ID: uuid.New(), ListenerType: mailfacts.ListenerMTA}
	facts, err := simulationFacts(listener, "acme", SimulationFixture{
		Auth:     map[string]json.RawMessage{"spf": json.RawMessage(`{"status":"pass"}`)},
		Verdicts: map[string]json.RawMessage{"is_spam": json.RawMessage(`true`)},
	})
	require.NoError(t, err)
	assert.Equal(t, "pass", facts.Auth.SPF.Status)
	assert.False(t, facts.Verdicts.IsSkipped)
	assert.True(t, facts.Verdicts.IsSpam)
}

func TestSimulationFactsRefuseUnknownOverrides(t *testing.T) {
	listener := db.Listener{ID: uuid.New(), ListenerType: mailfacts.ListenerMTA}
	_, err := simulationFacts(listener, "acme", SimulationFixture{
		Auth: map[string]json.RawMessage{"spf": json.RawMessage(`{"nope":true}`)},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "auth")
}

func TestSimulationHTTPAnswersFromStubs(t *testing.T) {
	stubs := simulationHTTP{
		{Endpoint: "hook", Status: 202, Body: `{"ok":true}`, Headers: map[string]string{"X-Test": "1"}},
		{Endpoint: "broken", Error: "connection refused"},
	}
	response := stubs.Call(context.Background(), policy.HTTPRequest{Endpoint: "hook"})
	assert.Equal(t, 202, response.Status)
	assert.Equal(t, `{"ok":true}`, string(response.Body))
	assert.Equal(t, "1", response.Headers["X-Test"])

	response = stubs.Call(context.Background(), policy.HTTPRequest{Endpoint: "broken"})
	assert.Equal(t, "connection refused", response.Err)

	response = stubs.Call(context.Background(), policy.HTTPRequest{Endpoint: "missing"})
	assert.Contains(t, response.Err, "no simulation stub")
}

// The simulator runs the compiled revision and reports the staged intents and the listener-type
// default, without delivering anything.
func TestSimulateRunsTheRevision(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerSubmission)
	source := `function handle(mail, corbie)
  corbie.header:set("X-Sim", "1")
end`
	report, err := policy.Validate(context.Background(), engine, source, listener.ListenerType, nil)
	require.NoError(t, err)
	require.True(t, report.Valid(), "diagnostics: %+v", report.Diagnostics)
	row := storedRevision(t, listener, 1, statusDraft, source, report.Bytecode, report.Dependencies)
	svc := &Service{store: &fakeStore{listener: listener, revision: row}, engine: engine}

	outcome, err := svc.Simulate(context.Background(), testTenant(), listener.ID, 1, SimulationInput{})
	require.NoError(t, err)
	assert.Equal(t, policy.KindDeliverShared, outcome.Terminal.Kind)
	assert.True(t, outcome.DefaultApplied)
	require.Len(t, outcome.Intents, 1)
	assert.Equal(t, policy.KindHeaderSet, outcome.Intents[0].Kind)
	assert.Equal(t, "X-Sim", outcome.Intents[0].Header)
}

func TestSimulateRefusesAnUncompiledRevision(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	row := storedRevision(t, listener, 1, statusDraft, "function handle(", nil, policy.Dependencies{})
	svc := &Service{store: &fakeStore{listener: listener, revision: row}, engine: newEngine(t)}

	_, err := svc.Simulate(context.Background(), testTenant(), listener.ID, 1, SimulationInput{})
	require.ErrorIs(t, err, ErrNotSimulatable)
}

func TestSimulateRefusesAnOldRevisionWithOversizedLiteralTimeout(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	source := `local deps = { endpoint = { "hook" } }
function handle(mail, corbie)
  corbie.http{ ref = "hook", timeout_ms = 900 }
end`
	row := storedRevision(t, listener, 1, statusDraft, source, []byte{1}, policy.Dependencies{
		Names: map[policy.DepKind][]string{policy.DepEndpoint: {"hook"}},
	})
	svc := &Service{store: &fakeStore{listener: listener, revision: row}, engine: engine}

	_, err := svc.Simulate(context.Background(), testTenant(), listener.ID, 1, SimulationInput{})
	require.ErrorIs(t, err, ErrNotSimulatable)
	assert.Contains(t, err.Error(), "maximum is 800")
}

func TestSimulateRefusesBodyScriptWithoutBodyAccess(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	source := "function handle(mail, corbie)\n  local text = mail.body:text(16)\nend"
	report, err := policy.Validate(context.Background(), engine, source, listener.ListenerType, nil)
	require.NoError(t, err)
	require.True(t, report.Valid(), "diagnostics: %+v", report.Diagnostics)
	row := storedRevision(t, listener, 1, statusDraft, source, report.Bytecode, report.Dependencies)
	svc := &Service{store: &fakeStore{listener: listener, revision: row}, engine: engine}

	_, err = svc.Simulate(context.Background(), testTenant(), listener.ID, 1, SimulationInput{})
	require.ErrorIs(t, err, ErrBodyAccessRequired)

	listener.ScriptBodyAccess = true
	svc = &Service{store: &fakeStore{listener: listener, revision: row}, engine: engine}
	_, err = svc.Simulate(context.Background(), testTenant(), listener.ID, 1, SimulationInput{
		Fixture: SimulationFixture{BodyText: "hello"},
	})
	require.NoError(t, err)
}

func TestSimulateRefusesAnInvalidFixture(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	source := "function handle(mail, corbie)\nend"
	report, err := policy.Validate(context.Background(), engine, source, listener.ListenerType, nil)
	require.NoError(t, err)
	row := storedRevision(t, listener, 1, statusDraft, source, report.Bytecode, report.Dependencies)
	svc := &Service{store: &fakeStore{listener: listener, revision: row}, engine: engine}

	_, err = svc.Simulate(context.Background(), testTenant(), listener.ID, 1, SimulationInput{
		Fixture: SimulationFixture{Headers: []SimulationHeader{{Name: "Subject", Value: "a\nb"}}},
	})
	require.ErrorIs(t, err, ErrFixtureInvalid)
}
