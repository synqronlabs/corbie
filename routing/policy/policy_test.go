// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/synqronlabs/raven/mail"

	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/luabox"
	"corbie.sh/routing/recipientsets"
)

func newEngine(tb testing.TB) *luabox.Engine {
	tb.Helper()
	engine, err := luabox.NewEngine(context.Background())
	if errors.Is(err, luabox.ErrGuestUnavailable) {
		tb.Skip("SKIPPING routing script tests: guest artifact missing; run make luabox-wasm")
	}
	if err != nil {
		tb.Fatalf("NewEngine: %v", err)
	}
	tb.Cleanup(func() { _ = engine.Close(context.Background()) })
	return engine
}

type stubResolver struct{ invalid map[string]bool }

func (r stubResolver) Resolve(_ context.Context, kind DepKind, name string) (string, error) {
	if r.invalid[name] {
		return "", errors.Join(ErrResourceInvalid, errors.New(string(kind)+" "+name+" is not verified"))
	}
	if kind == DepPool {
		return "0190b5b4-0000-7000-8000-000000000001", nil
	}
	return "id-" + name, nil
}

func publish(t *testing.T, engine *luabox.Engine, source, listenerType string) Revision {
	t.Helper()
	report, err := Validate(context.Background(), engine, source, listenerType, stubResolver{})
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !report.Valid() {
		t.Fatalf("Validate diagnostics: %+v", report.Diagnostics)
	}
	return Revision{ID: uuid.New(), ListenerID: uuid.New(), Number: 1, Bytecode: report.Bytecode, Dependencies: report.Dependencies}
}

func mtaFacts() *mailfacts.Facts {
	return &mailfacts.Facts{
		ListenerID:     uuid.New(),
		ListenerType:   mailfacts.ListenerMTA,
		ListenerStream: "transactional",
		TenantID:       uuid.New(),
		TenantSlug:     "acme",
		MessageRef:     "ref-1",
		SizeBytes:      1200,
		BodyKnown:      true,
		MailFrom:       "sender@partner.example",
		RcptTo:         []string{"support@acme.example"},
		Rcpt:           "support@acme.example",
		RouteDomain:    "acme.example",
		RouteLocalPart: "support",
		Headers: mail.Headers{
			{Name: "From", Value: "Sender <sender@partner.example>"},
			{Name: "Subject", Value: "Hello World"},
			{Name: "Message-ID", Value: "<m1@partner.example>"},
		},
		Auth: &mailfacts.Auth{DKIM: mailfacts.DKIM{
			Status: "pass", AnyPass: true, AnyAlignedPass: true,
			Results: []mailfacts.DKIMResult{{Status: "pass", Domain: "partner.example", SignedHeaders: []string{"from", "subject", "x-oversigned"}}},
		}},
		Verdicts:   &mailfacts.Verdicts{Score: 1, RequiredScore: 5},
		ReceivedAt: time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC),
	}
}

func submissionFacts() *mailfacts.Facts {
	return &mailfacts.Facts{
		ListenerID:     uuid.New(),
		ListenerType:   mailfacts.ListenerSubmission,
		ListenerStream: "marketing",
		TenantSlug:     "acme",
		MailFrom:       "news@acme.example",
		RcptTo:         []string{"a@example.net", "vip@example.org"},
		Headers:        mail.Headers{{Name: "From", Value: "news@acme.example"}, {Name: "Subject", Value: "News"}},
		Session:        mailfacts.Session{RemoteAddr: "203.0.113.9:4567"},
		ReceivedAt:     time.Now(),
	}
}

func evaluate(t *testing.T, engine *luabox.Engine, source string, facts *mailfacts.Facts, input Input) *Outcome {
	t.Helper()
	revision := publish(t, engine, source, facts.ListenerType)
	input.Facts = facts
	outcome, err := NewEvaluator(engine).Evaluate(context.Background(), revision, input)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	return outcome
}

func TestEmptyScriptsApplyTypeDefaults(t *testing.T) {
	engine := newEngine(t)
	mta := evaluate(t, engine, "function handle(mail, corbie)\nend", mtaFacts(), Input{})
	if mta.Terminal.Kind != KindDrop || !mta.DefaultApplied {
		t.Fatalf("MTA default = %+v, want drop", mta.Terminal)
	}
	submission := evaluate(t, engine, "function handle(mail, corbie)\nend", submissionFacts(), Input{})
	if submission.Terminal.Kind != KindDeliverShared || !submission.DefaultApplied {
		t.Fatalf("submission default = %+v, want deliver.shared", submission.Terminal)
	}
}

func TestForwardThenRelay(t *testing.T) {
	engine := newEngine(t)
	source := `
local deps = { forward = { "owner-inbox" }, relay = { "internal-mailhub" } }
function handle(mail, corbie)
  if mail.auth.dkim.any_aligned_pass then
    corbie.forward:smtp{ ref = "owner-inbox" }
  end
  return corbie.relay:smtp{ ref = "internal-mailhub" }
end`
	outcome := evaluate(t, engine, source, mtaFacts(), Input{})
	if outcome.Terminal.Kind != KindRelaySMTP || outcome.Terminal.Ref != "internal-mailhub" || outcome.DefaultApplied {
		t.Fatalf("terminal = %+v", outcome.Terminal)
	}
	if len(outcome.Intents) != 1 || outcome.Intents[0].Kind != KindForwardSMTP {
		t.Fatalf("intents = %+v", outcome.Intents)
	}

	unaligned := mtaFacts()
	unaligned.Auth.DKIM.AnyAlignedPass = false
	source = strings.Replace(source, "if mail.auth.dkim.any_aligned_pass then", "if true then", 1)
	outcome = evaluate(t, engine, source, unaligned, Input{})
	if len(outcome.Intents) != 0 || len(outcome.Skipped) != 1 || outcome.Terminal.Kind != KindRelaySMTP {
		t.Fatalf("forward without aligned DKIM: intents %+v skipped %+v terminal %+v", outcome.Intents, outcome.Skipped, outcome.Terminal)
	}
}

func TestComputedArchiveKeyAndDrop(t *testing.T) {
	engine := newEngine(t)
	source := `
local deps = { storage = { "inbound-archive" } }
function handle(mail, corbie)
  local key = string.format("support/%s/%s/%02d/%s/%s.eml",
    mail.route.domain, mail.received_at.yyyy, tonumber(mail.received_at.mm),
    mail.route.local_part, corbie.hash:sha256_hex(mail.message.message_id):sub(1, 16))
  corbie.archive:s3{ ref = "inbound-archive", key = key }
end`
	outcome := evaluate(t, engine, source, mtaFacts(), Input{})
	if outcome.Terminal.Kind != KindDrop || len(outcome.Intents) != 1 {
		t.Fatalf("outcome = %+v", outcome)
	}
	if key := outcome.Intents[0].Key; !strings.HasPrefix(key, "support/acme.example/2026/03/support/") || !strings.HasSuffix(key, ".eml") {
		t.Fatalf("key = %q", key)
	}

	bad := evaluate(t, engine, `
local deps = { storage = { "inbound-archive" } }
function handle(mail, corbie) corbie.archive:s3{ ref = "inbound-archive", key = "../escape.eml" } end`, mtaFacts(), Input{})
	if bad.Fault == nil || bad.Fault.Reason != FaultReasonInvalidEffect || len(bad.Intents) != 0 {
		t.Fatalf("traversal key outcome = %+v, want invalid-effect fault", bad)
	}
}

func TestRejectDiscardsStagedEffectsAndComputesText(t *testing.T) {
	engine := newEngine(t)
	outcome := evaluate(t, engine, `
function handle(mail, corbie)
  corbie.header:set("X-Seen", "1")
  return corbie.reject{ text = "mail for " .. mail.route.domain .. " is closed", reason = "closed" }
end`, mtaFacts(), Input{})
	if outcome.Terminal.Kind != KindReject || outcome.Terminal.Code != 550 || outcome.Terminal.Enhanced != "5.7.1" || outcome.Terminal.Text != "mail for acme.example is closed" {
		t.Fatalf("terminal = %+v", outcome.Terminal)
	}
	if len(outcome.Intents) != 0 {
		t.Fatalf("reject kept intents %+v", outcome.Intents)
	}
}

func TestDeferCodesStayInRange(t *testing.T) {
	engine := newEngine(t)
	outcome := evaluate(t, engine, `function handle(mail, corbie) return corbie.defer{ code = 452 } end`, submissionFacts(), Input{})
	if outcome.Terminal.Kind != KindDefer || outcome.Terminal.Code != 452 || outcome.Terminal.Enhanced != DefaultDeferEnhanced {
		t.Fatalf("terminal = %+v", outcome.Terminal)
	}
	bad := evaluate(t, engine, `function handle(mail, corbie) return corbie.defer{ code = 550 } end`, submissionFacts(), Input{})
	if bad.Fault == nil || bad.Terminal.Kind != KindDeliverShared {
		t.Fatalf("5xx defer = %+v, want fault and default delivery", bad)
	}
}

func TestInboundHeaderEditsRespectDKIM(t *testing.T) {
	engine := newEngine(t)
	outcome := evaluate(t, engine, `
function handle(mail, corbie)
  if not mail.auth.dkim:covers("x-corbie-route") then
    corbie.header:set("X-Corbie-Route", "tenant-" .. mail.tenant.slug)
  end
  corbie.header:set("Subject", "[tagged]")
  corbie.header:set("X-Oversigned", "1")
end`, mtaFacts(), Input{})
	if len(outcome.Intents) != 1 || outcome.Intents[0].Header != "X-Corbie-Route" || outcome.Intents[0].Value != "tenant-acme" {
		t.Fatalf("intents = %+v", outcome.Intents)
	}
	if len(outcome.Skipped) != 2 {
		t.Fatalf("skipped = %+v, want the signed and oversigned headers", outcome.Skipped)
	}
	if outcome.Terminal.Kind != KindDrop {
		t.Fatalf("a skip changed the terminal: %+v", outcome.Terminal)
	}
}

func TestProtectedHeaderIsAFault(t *testing.T) {
	engine := newEngine(t)
	outcome := evaluate(t, engine, `
function handle(mail, corbie)
  local name = "DKIM" .. "-Signature"
  corbie.header:set(name, "x")
end`, submissionFacts(), Input{})
	if outcome.Fault == nil || outcome.Terminal.Kind != KindDeliverShared {
		t.Fatalf("outcome = %+v, want fault with default delivery", outcome)
	}
}

func TestRecipientSetsAndDedicatedPool(t *testing.T) {
	engine := newEngine(t)
	snapshot, err := recipientsets.SnapshotFromAddresses(map[string][]string{"vip": {"vip@example.org"}})
	if err != nil {
		t.Fatal(err)
	}
	outcome := evaluate(t, engine, `
local deps = { pool = { "vip-outbound" }, sets = { "vip" } }
function handle(mail, corbie)
  if corbie.sets:any("vip", mail.envelope.rcpt_to) then
    return corbie.deliver:dedicated{ pool = "vip-outbound" }
  end
end`, submissionFacts(), Input{Sets: snapshot})
	if outcome.Terminal.Kind != KindDeliverDedicated || outcome.Terminal.PoolID != "0190b5b4-0000-7000-8000-000000000001" {
		t.Fatalf("terminal = %+v", outcome.Terminal)
	}

	failing := recipientsets.NewLazySource(func() (recipientsets.Snapshot, error) { return nil, errors.New("db down") })
	revision := publish(t, engine, `
local deps = { sets = { "vip" } }
function handle(mail, corbie) corbie.sets:contains("vip", mail.envelope.mail_from) end`, mailfacts.ListenerSubmission)
	_, err = NewEvaluator(engine).Evaluate(context.Background(), revision, Input{Facts: submissionFacts(), Sets: failing})
	if err == nil {
		t.Fatal("a recipient-set load failure was not an infrastructure error")
	}
}

func TestUndeclaredComputedNameFaults(t *testing.T) {
	engine := newEngine(t)
	outcome := evaluate(t, engine, `
local deps = { forward = { "a" } }
function handle(mail, corbie)
  local name = "b"
  corbie.forward:smtp{ ref = name }
end`, mtaFacts(), Input{})
	if outcome.Fault == nil || !strings.Contains(outcome.Fault.Message, "not declared") {
		t.Fatalf("outcome = %+v, want undeclared-name fault", outcome)
	}
}

func TestFaultKeepsLogsAndAppliesDefault(t *testing.T) {
	engine := newEngine(t)
	outcome := evaluate(t, engine, "function handle(mail, corbie)\n  corbie.log('start')\n  corbie.header:set('X-A', '1')\n  local x = nil + 1\nend", submissionFacts(), Input{})
	if outcome.Fault == nil || outcome.Fault.Line != 4 || outcome.Fault.Reason != FaultReasonRuntime {
		t.Fatalf("fault = %+v", outcome.Fault)
	}
	if len(outcome.Intents) != 0 || outcome.Terminal.Kind != KindDeliverShared {
		t.Fatalf("outcome = %+v, want staged intents discarded", outcome)
	}
	if len(outcome.Logs) != 2 || outcome.Logs[0] != "start" || !strings.Contains(outcome.Logs[1], "line 4") {
		t.Fatalf("logs = %q", outcome.Logs)
	}
}

func TestQuarantineAndPublishReset(t *testing.T) {
	engine := newEngine(t)
	evaluator := NewEvaluator(engine)
	revision := publish(t, engine, `function handle(mail, corbie) error("bug") end`, mailfacts.ListenerMTA)
	for range QuarantineFaults {
		if _, err := evaluator.Evaluate(context.Background(), revision, Input{Facts: mtaFacts()}); err != nil {
			t.Fatal(err)
		}
	}
	outcome, err := evaluator.Evaluate(context.Background(), revision, Input{Facts: mtaFacts()})
	if err != nil || outcome.Fault == nil || outcome.Fault.Reason != FaultReasonQuarantined {
		t.Fatalf("outcome = %+v, %v, want quarantined", outcome, err)
	}
	fixed := publish(t, engine, `function handle(mail, corbie) end`, mailfacts.ListenerMTA)
	fixed.ListenerID = revision.ListenerID
	outcome, err = evaluator.Evaluate(context.Background(), fixed, Input{Facts: mtaFacts()})
	if err != nil || outcome.Fault != nil {
		t.Fatalf("published fix outcome = %+v, %v, want quarantine lifted", outcome, err)
	}
}

func TestMTAScriptFaultDefers(t *testing.T) {
	engine := newEngine(t)
	outcome := evaluate(t, engine, "function handle(mail, corbie)\n  corbie.header:set('X-A', '1')\n  error('bug')\nend", mtaFacts(), Input{})
	if outcome.Fault == nil || outcome.Fault.Reason != FaultReasonRuntime {
		t.Fatalf("fault = %+v", outcome.Fault)
	}
	if outcome.Terminal.Kind != KindDefer || outcome.Terminal.Code != DefaultDeferCode || outcome.DefaultApplied {
		t.Fatalf("terminal = %+v, default = %v; want a 451 deferral so accepted mail is never lost", outcome.Terminal, outcome.DefaultApplied)
	}
	if len(outcome.Intents) != 0 {
		t.Fatalf("intents = %+v, want staged intents discarded", outcome.Intents)
	}
}

func TestTransactionBudgetExhaustedDefersWithoutQuarantine(t *testing.T) {
	engine := newEngine(t)
	evaluator := NewEvaluator(engine)
	revision := publish(t, engine, `function handle(mail, corbie) end`, mailfacts.ListenerMTA)
	spent := Input{Facts: mtaFacts(), Deadline: time.Now().Add(-time.Millisecond)}
	for range QuarantineFaults + 1 {
		outcome, err := evaluator.Evaluate(context.Background(), revision, spent)
		if err != nil {
			t.Fatal(err)
		}
		if outcome.Fault == nil || outcome.Fault.Reason != FaultReasonBudgetExhausted || outcome.Terminal.Kind != KindDefer {
			t.Fatalf("outcome = %+v", outcome)
		}
	}
	outcome, err := evaluator.Evaluate(context.Background(), revision, Input{Facts: mtaFacts()})
	if err != nil || outcome.Fault != nil {
		t.Fatalf("outcome = %+v, %v; a spent transaction budget is not the script's fault and must not quarantine it", outcome, err)
	}
}

type stubHTTP struct {
	response HTTPResponse
	requests []HTTPRequest
}

func (s *stubHTTP) Call(_ context.Context, request HTTPRequest) HTTPResponse {
	s.requests = append(s.requests, request)
	return s.response
}

func TestHTTPDecisionPoint(t *testing.T) {
	engine := newEngine(t)
	source := `
local deps = { endpoint = { "risk-check" } }
function handle(mail, corbie)
  local r = corbie.http{ ref = "risk-check", body = corbie.json:encode{ from = mail.envelope.mail_from }, timeout_ms = tonumber("900") }
  if r.error ~= nil or r.status ~= 200 then
    return corbie.defer{ text = "risk service unavailable" }
  end
  if r.json.verdict == "block" then
    return corbie.reject{ text = "rejected by recipient policy", reason = "risk_block" }
  end
  corbie.header:set("X-Corbie-Risk-Score", tostring(r.json.score))
end`
	block := &stubHTTP{response: HTTPResponse{Status: 200, Body: []byte(`{"verdict":"block","score":9}`)}}
	outcome := evaluate(t, engine, source, mtaFacts(), Input{HTTP: block})
	if outcome.Terminal.Kind != KindReject || len(outcome.HTTPCalls) != 1 {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := block.requests[0]; got.Timeout != MaxHTTPTimeout || string(got.Body) != `{"from":"sender@partner.example"}` || got.Method != http.MethodPost {
		t.Fatalf("request = %+v", got)
	}

	down := &stubHTTP{response: HTTPResponse{Err: "connection refused"}}
	outcome = evaluate(t, engine, source, mtaFacts(), Input{HTTP: down})
	if outcome.Terminal.Kind != KindDefer || outcome.HTTPCalls[0].Error != "connection refused" {
		t.Fatalf("outcome = %+v", outcome)
	}

	allow := &stubHTTP{response: HTTPResponse{Status: 200, Body: []byte(`{"verdict":"allow","score":1.5}`)}}
	outcome = evaluate(t, engine, source, mtaFacts(), Input{HTTP: allow})
	if len(outcome.Intents) != 1 || outcome.Intents[0].Value != "1.5" {
		t.Fatalf("outcome = %+v", outcome)
	}

	loop := evaluate(t, engine, `
local deps = { endpoint = { "risk-check" } }
function handle(mail, corbie) for i = 1, 3 do corbie.http{ ref = "risk-check" } end end`, mtaFacts(), Input{HTTP: allow})
	if loop.Fault == nil || !strings.Contains(loop.Fault.Message, "2 calls") {
		t.Fatalf("outcome = %+v, want the call cap to fault", loop)
	}
}

func TestHelpers(t *testing.T) {
	engine := newEngine(t)
	outcome := evaluate(t, engine, `
function handle(mail, corbie)
  corbie.log(corbie.addr:domain("Someone@Example.COM"))
  corbie.log(corbie.addr["local"](corbie.addr, "someone@example.com"))
  corbie.log(tostring(corbie.addr:domain("not an address")))
  corbie.log(tostring(corbie.cidr:contains(mail.session.remote_addr, "203.0.113.0/24")))
  corbie.log(corbie.text:slugify("Hello, World! Ünïcode"))
  local v, err = corbie.json:decode("{bad")
  corbie.log(tostring(v) .. " " .. tostring(err ~= nil))
  corbie.log(corbie.json:encode{ list = { 1, 2 }, empty = {} })
end`, submissionFacts(), Input{})
	want := []string{"example.com", "someone", "nil", "true", "hello-world-n-code", "nil true", `{"empty":{},"list":[1,2]}`}
	if strings.Join(outcome.Logs, "|") != strings.Join(want, "|") {
		t.Fatalf("logs = %q, want %q", outcome.Logs, want)
	}
}

func TestSubmissionTransactionView(t *testing.T) {
	engine := newEngine(t)
	outcome := evaluate(t, engine, `
function handle(mail, corbie)
  if mail.listener.stream == "marketing" then
    corbie.header:append("List-Unsubscribe", "<mailto:unsubscribe@" .. mail.sender.domain .. ">")
  end
  corbie.recipients:add("compliance@" .. mail.tenant.slug .. ".example.net")
  corbie.log(#mail.envelope.rcpt_to .. " " .. mail.from.address .. " " .. mail.from.count)
end`, submissionFacts(), Input{})
	if len(outcome.Intents) != 2 || outcome.Intents[1].Address != "compliance@acme.example.net" {
		t.Fatalf("intents = %+v", outcome.Intents)
	}
	if outcome.Logs[0] != "2 news@acme.example 1" {
		t.Fatalf("logs = %q", outcome.Logs)
	}
}

// A message for several recipients on one listener runs the same revision
// once per recipient. Identical corbie.http calls share one endpoint call per
// transaction; a different request, or a different revision, does not.
func TestHTTPCacheSharesIdenticalCallsWithinATransaction(t *testing.T) {
	engine := newEngine(t)
	evaluator := NewEvaluator(engine)
	source := `
local deps = { endpoint = { "classifier" } }
function handle(mail, corbie)
  local r = corbie.http{ ref = "classifier", body = corbie.json:encode{ from = mail.envelope.mail_from } }
  if r.error ~= nil then
    return corbie.defer{}
  end
  corbie.header:set("X-Label", r.json.label)
end`
	revision := publish(t, engine, source, mailfacts.ListenerMTA)
	classifier := &stubHTTP{response: HTTPResponse{Status: 200, Body: []byte(`{"label":"invoice"}`)}}
	cache := NewHTTPCache()

	first, err := evaluator.Evaluate(context.Background(), revision, Input{Facts: mtaFacts(), HTTP: classifier, HTTPCache: cache})
	if err != nil {
		t.Fatal(err)
	}
	second, err := evaluator.Evaluate(context.Background(), revision, Input{Facts: mtaFacts(), HTTP: classifier, HTTPCache: cache})
	if err != nil {
		t.Fatal(err)
	}
	if len(classifier.requests) != 1 {
		t.Fatalf("endpoint calls = %d, want 1 for identical requests in one transaction", len(classifier.requests))
	}
	if first.HTTPCalls[0].Cached || !second.HTTPCalls[0].Cached {
		t.Fatalf("cached flags = %v, %v; want false, true", first.HTTPCalls[0].Cached, second.HTTPCalls[0].Cached)
	}
	if second.Intents[0].Value != "invoice" {
		t.Fatalf("second recipient intents = %+v, want the shared response", second.Intents)
	}

	other := mtaFacts()
	other.MailFrom = "someone-else@partner.example"
	if _, err := evaluator.Evaluate(context.Background(), revision, Input{Facts: other, HTTP: classifier, HTTPCache: cache}); err != nil {
		t.Fatal(err)
	}
	if len(classifier.requests) != 2 {
		t.Fatalf("endpoint calls = %d, want a new call for a different body", len(classifier.requests))
	}

	revised := publish(t, engine, source, mailfacts.ListenerMTA)
	if _, err := evaluator.Evaluate(context.Background(), revised, Input{Facts: mtaFacts(), HTTP: classifier, HTTPCache: cache}); err != nil {
		t.Fatal(err)
	}
	if len(classifier.requests) != 3 {
		t.Fatalf("endpoint calls = %d, want revisions never to share responses", len(classifier.requests))
	}
}

// Every recipient sees the same answer, so a failed call is shared too, and a
// later recipient does not spend its budget waiting on a failing endpoint. A
// call refused before the HTTP caller for lack of budget reaches no endpoint
// and is not cached.
func TestHTTPCacheSharesFailuresButNotExhaustedBudget(t *testing.T) {
	engine := newEngine(t)
	evaluator := NewEvaluator(engine)
	source := `
local deps = { endpoint = { "classifier" } }
function handle(mail, corbie)
  local r = corbie.http{ ref = "classifier", body = "same" }
  if r.error ~= nil then
    return corbie.defer{ text = r.error }
  end
end`
	revision := publish(t, engine, source, mailfacts.ListenerMTA)
	down := &stubHTTP{response: HTTPResponse{Err: "timeout"}}
	cache := NewHTTPCache()
	for range 2 {
		outcome, err := evaluator.Evaluate(context.Background(), revision, Input{Facts: mtaFacts(), HTTP: down, HTTPCache: cache})
		if err != nil || outcome.Terminal.Kind != KindDefer {
			t.Fatalf("outcome = %+v, %v", outcome, err)
		}
	}
	if len(down.requests) != 1 {
		t.Fatalf("endpoint calls = %d, want the failure shared", len(down.requests))
	}

	fresh := NewHTTPCache()
	spent := &host{deps: revision.Dependencies, http: down, budget: time.Now().Add(-time.Millisecond), httpCache: fresh, revisionID: revision.ID}
	result, err := spent.callHTTP(context.Background(), []any{map[string]any{"ref": "classifier", "body": "same"}})
	if err != nil {
		t.Fatal(err)
	}
	if fields, _ := result.(map[string]any); fields["error"] != "invocation budget exhausted" {
		t.Fatalf("result = %+v, want a local budget refusal", result)
	}
	if len(down.requests) != 1 {
		t.Fatalf("endpoint calls = %d, want no call once the budget is spent", len(down.requests))
	}
	if _, ok := fresh.get(httpRequestKey(revision.ID, HTTPRequest{Endpoint: "classifier", Method: "POST", Body: []byte("same")})); ok {
		t.Fatal("a call refused for lack of budget must not be cached")
	}
}

// Local caller refusals are results too: the first recipient's answer is
// cached so every recipient of the same message sees it, including an
// endpoint unavailable, an open circuit, a concurrency cap, an invalid method,
// or an invalid header.
func TestHTTPCacheCachesCallerRefusals(t *testing.T) {
	engine := newEngine(t)
	evaluator := NewEvaluator(engine)
	source := `
local deps = { endpoint = { "classifier" } }
function handle(mail, corbie)
  local r = corbie.http{ ref = "classifier", body = "same" }
  if r.error ~= nil then
    return corbie.defer{ text = r.error }
  end
end`
	revision := publish(t, engine, source, mailfacts.ListenerMTA)
	refusals := []struct {
		name string
		err  string
	}{
		{"unavailable", HTTPErrorEndpointUnavailable},
		{"circuit", HTTPErrorCircuitOpen},
		{"concurrency", HTTPErrorConcurrencyLimit},
		{"method", `method "CONNECT" is not allowed`},
		{"header", `request header "Host" is not settable`},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			caller := &stubHTTP{response: HTTPResponse{Err: tc.err}}
			cache := NewHTTPCache()
			for i := range 2 {
				outcome, err := evaluator.Evaluate(context.Background(), revision, Input{Facts: mtaFacts(), HTTP: caller, HTTPCache: cache})
				if err != nil || outcome.Terminal.Kind != KindDefer || outcome.Terminal.Text != tc.err {
					t.Fatalf("outcome = %+v, %v", outcome, err)
				}
				if outcome.HTTPCalls[0].Cached != (i == 1) {
					t.Fatalf("cached = %v on call %d, want refusal shared", outcome.HTTPCalls[0].Cached, i)
				}
			}
			if len(caller.requests) != 1 {
				t.Fatalf("endpoint calls = %d, want the refusal shared", len(caller.requests))
			}
		})
	}
}

// The audit record reports the timeout actually used after the 800 ms cap and
// the remaining transaction budget.
func TestHTTPCallRecordReportsTheTimeoutUsed(t *testing.T) {
	engine := newEngine(t)
	source := `
local deps = { endpoint = { "classifier" } }
function handle(mail, corbie)
  local r = corbie.http{ ref = "classifier", body = "same" }
end`
	revision := publish(t, engine, source, mailfacts.ListenerMTA)
	caller := &stubHTTP{response: HTTPResponse{Status: 200}}
	outcome, err := NewEvaluator(engine).Evaluate(context.Background(), revision, Input{Facts: mtaFacts(), HTTP: caller})
	if err != nil {
		t.Fatal(err)
	}
	if len(caller.requests) != 1 || caller.requests[0].Timeout != DefaultHTTPTimeout {
		t.Fatalf("default request = %+v, want timeout %s", caller.requests, DefaultHTTPTimeout)
	}
	if outcome.HTTPCalls[0].TimeoutMS != DefaultHTTPTimeout.Milliseconds() {
		t.Fatalf("timeout_ms = %d, want %d", outcome.HTTPCalls[0].TimeoutMS, DefaultHTTPTimeout.Milliseconds())
	}

	clampedSource := strings.Replace(source, `ref = "classifier", body`, `ref = "classifier", timeout_ms = tonumber("2000"), body`, 1)
	clampedRevision := publish(t, engine, clampedSource, mailfacts.ListenerMTA)
	clampedCaller := &stubHTTP{response: HTTPResponse{Status: 200}}
	outcome, err = NewEvaluator(engine).Evaluate(context.Background(), clampedRevision, Input{Facts: mtaFacts(), HTTP: clampedCaller})
	if err != nil {
		t.Fatal(err)
	}
	if clampedCaller.requests[0].Timeout != MaxHTTPTimeout || outcome.HTTPCalls[0].TimeoutMS != MaxHTTPTimeout.Milliseconds() {
		t.Fatalf("clamped request = %+v, trace timeout_ms = %d, want %d", clampedCaller.requests[0], outcome.HTTPCalls[0].TimeoutMS, MaxHTTPTimeout.Milliseconds())
	}

	budgetCaller := &stubHTTP{response: HTTPResponse{Status: 200}}
	h := &host{
		deps: Dependencies{Names: map[DepKind][]string{DepEndpoint: {"classifier"}}}, http: budgetCaller,
		budget: time.Now().Add(150 * time.Millisecond), httpCache: NewHTTPCache(), revisionID: uuid.New(),
	}
	if _, err := h.callHTTP(context.Background(), []any{map[string]any{"ref": "classifier", "timeout_ms": int64(800)}}); err != nil {
		t.Fatal(err)
	}
	if budgetCaller.requests[0].Timeout > 150*time.Millisecond || h.httpCalls[0].TimeoutMS != budgetCaller.requests[0].Timeout.Milliseconds() {
		t.Fatalf("budget-limited request timeout = %s, trace timeout_ms = %d", budgetCaller.requests[0].Timeout, h.httpCalls[0].TimeoutMS)
	}
}

// A classifier script reads the content facts through the sandbox: the
// attachments, the links (with mismatched-domain detection), and HTML text
// when the message has no text/plain part.
func TestScriptsReadContentFacts(t *testing.T) {
	engine := newEngine(t)
	source := `
function handle(mail, corbie)
  local attachments = mail.body:attachments()
  local links = mail.body:links()
  corbie.header:set("X-Attachments", tostring(#attachments) .. ":" .. attachments[1].filename .. ":" .. tostring(attachments[1].size_bytes))
  corbie.header:set("X-Hosts", table.concat(links.hosts, ","))
  if #links.mismatched > 0 then
    corbie.header:set("X-Mismatch", links.mismatched[1].text_host .. "->" .. links.mismatched[1].href_host)
  end
  corbie.header:set("X-Text", (mail.body:text(64):gsub("\n", "|")))
  if mail.body:attachments() ~= attachments then
    error("repeated calls must reuse the decoded result")
  end
end`
	facts := mtaFacts()
	facts.Content = mailfacts.ContentFromParts("", `<p>Pay now</p><a href="https://evil.example.net/x">www.bank.example.com</a>`,
		[]mailfacts.Attachment{{Filename: "invoice.pdf.exe", ContentType: "application/octet-stream", SizeBytes: 4096}})
	outcome := evaluate(t, engine, source, facts, Input{})
	if outcome.Fault != nil {
		t.Fatalf("fault = %+v, logs = %q", outcome.Fault, outcome.Logs)
	}
	got := map[string]string{}
	for _, intent := range outcome.Intents {
		got[intent.Header] = intent.Value
	}
	want := map[string]string{
		"X-Attachments": "1:invoice.pdf.exe:4096",
		"X-Hosts":       "evil.example.net",
		"X-Mismatch":    "www.bank.example.com->evil.example.net",
		"X-Text":        "Pay now|www.bank.example.com",
	}
	for name, value := range want {
		if got[name] != value {
			t.Fatalf("%s = %q, want %q (all: %v)", name, got[name], value, got)
		}
	}
}

// A script can tell a capped list from a complete one.
func TestScriptsSeeContentTruncation(t *testing.T) {
	engine := newEngine(t)
	source := `
function handle(mail, corbie)
  local attachments, truncated, count = mail.body:attachments()
  local links = mail.body:links()
  corbie.header:set("X-Attachments", #attachments .. ":" .. tostring(truncated) .. ":" .. count)
  corbie.header:set("X-Links", tostring(links.truncated) .. ":" .. links.url_count .. ":" .. links.host_count .. ":" .. links.mismatched_count)
  corbie.header:set("X-From", mail.from.address .. ":" .. mail.from.mailbox_count)
end`
	attachments := make([]mailfacts.Attachment, mailfacts.MaxAttachments+1)
	for i := range attachments {
		attachments[i] = mailfacts.Attachment{Filename: fmt.Sprintf("f%d.txt", i)}
	}
	facts := mtaFacts()
	facts.Headers[0] = mail.Header{Name: "From", Value: "ceo@yourco.example, x@evil.example"}
	facts.Content = mailfacts.ContentFromParts("https://a.example.com/x https://b.example.com/y", "", attachments)
	outcome := evaluate(t, engine, source, facts, Input{})
	if outcome.Fault != nil {
		t.Fatalf("fault = %+v, logs = %q", outcome.Fault, outcome.Logs)
	}
	got := map[string]string{}
	for _, intent := range outcome.Intents {
		got[intent.Header] = intent.Value
	}
	want := map[string]string{
		"X-Attachments": fmt.Sprintf("%d:true:%d", mailfacts.MaxAttachments, mailfacts.MaxAttachments+1),
		"X-Links":       "false:2:2:0",
		"X-From":        "ceo@yourco.example:2",
	}
	for name, value := range want {
		if got[name] != value {
			t.Fatalf("%s = %q, want %q (all: %v)", name, got[name], value, got)
		}
	}
}

// A script can tell whether mail.body:text returned all the text or only the requested prefix.
func TestScriptsSeeTextTruncation(t *testing.T) {
	engine := newEngine(t)
	source := `
function handle(mail, corbie)
  local text, truncated = mail.body:text(4)
  local full, full_truncated = mail.body:text(100)
  corbie.header:set("X-Text", text .. ":" .. tostring(truncated) .. ":" .. tostring(full_truncated))
end`
	facts := mtaFacts()
	facts.Content = mailfacts.ContentFromParts("hello world", "", nil)
	outcome := evaluate(t, engine, source, facts, Input{})
	if outcome.Fault != nil {
		t.Fatalf("fault = %+v, logs = %q", outcome.Fault, outcome.Logs)
	}
	if len(outcome.Intents) != 1 || outcome.Intents[0].Value != "hell:true:false" {
		t.Fatalf("intents = %+v", outcome.Intents)
	}
}

func TestContentFactsAreAbsentWithoutBodyAccess(t *testing.T) {
	engine := newEngine(t)
	outcome := evaluate(t, engine, `
function handle(mail, corbie)
  if mail.body:attachments() ~= nil or mail.body:links() ~= nil or mail.body:text(10) ~= nil then
    error("content must be absent without body access")
  end
end`, mtaFacts(), Input{})
	if outcome.Fault != nil {
		t.Fatalf("fault = %+v", outcome.Fault)
	}
}

func TestContentFactsRequireAColonCall(t *testing.T) {
	engine := newEngine(t)
	facts := mtaFacts()
	facts.Content = mailfacts.ContentFromParts("hi", "", nil)
	outcome := evaluate(t, engine, "function handle(mail, corbie)\n  local links = mail.body.links()\n  return links\nend", facts, Input{})
	if outcome.Fault == nil || !strings.Contains(outcome.Fault.Message, "mail.body:links() with a colon") || outcome.Fault.Line != 2 {
		t.Fatalf("fault = %+v, want a colon error at the tenant's line", outcome.Fault)
	}
}
