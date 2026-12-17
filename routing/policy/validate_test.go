// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

import (
	"context"
	"strings"
	"testing"

	"corbie.sh/mail/mailfacts"
)

func validateSource(t *testing.T, source, listenerType string, resolver Resolver) *Report {
	t.Helper()
	engine := newEngine(t)
	report, err := Validate(context.Background(), engine, source, listenerType, resolver)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	return report
}

func TestValidateDiagnosticsCarryPositions(t *testing.T) {
	cases := []struct {
		name         string
		listenerType string
		source       string
		line, column int
		contains     string
	}{
		{"syntax", mailfacts.ListenerMTA, "function handle(mail, corbie)\n  if then\nend", 2, 0, "unexpected symbol"},
		{"unknown member", mailfacts.ListenerMTA, "function handle(mail, corbie)\n  corbie.exec()\nend", 2, 10, `corbie has no member "exec"`},
		{"unknown method", mailfacts.ListenerMTA, "function handle(mail, corbie)\n  corbie.header:put('a', 'b')\nend", 2, 17, `no method "put"`},
		{"dot call", mailfacts.ListenerMTA, "function handle(mail, corbie)\n  corbie.header.set('X-A', 'b')\nend", 2, 16, "colon"},
		{"wrong listener", mailfacts.ListenerMTA, "function handle(mail, corbie)\n  return corbie.deliver:shared()\nend", 2, 17, "not available on mta"},
		{"wrong listener submission", mailfacts.ListenerSubmission, "function handle(mail, corbie)\n  corbie.forward:smtp{ ref = 'a' }\nend", 2, 10, "not available on submission"},
		{"missing deps kind", mailfacts.ListenerMTA, "function handle(mail, corbie)\n  corbie.forward:smtp{ ref = 'a' }\nend", 2, 10, "needs deps.forward"},
		{"undeclared literal", mailfacts.ListenerMTA, "local deps = { forward = { 'a' } }\nfunction handle(mail, corbie)\n  corbie.forward:smtp{ ref = 'b' }\nend", 3, 30, `forward "b" is not declared`},
		{"undeclared set", mailfacts.ListenerMTA, "local deps = { sets = { 'a' } }\nfunction handle(mail, corbie)\n  corbie.sets:contains('b', 'x@y.example')\nend", 3, 24, `recipient set "b"`},
		{"protected header", mailfacts.ListenerSubmission, "function handle(mail, corbie)\n  corbie.header:set('Message-ID', 'x')\nend", 2, 21, "protected"},
		{"singleton append", mailfacts.ListenerSubmission, "function handle(mail, corbie)\n  corbie.header:append('Subject', 'x')\nend", 2, 24, "only once"},
		{"unknown deps kind", mailfacts.ListenerMTA, "local deps = { mailbox = { 'a' } }\nfunction handle(mail, corbie) end", 1, 16, `unknown kind "mailbox"`},
		{"computed deps", mailfacts.ListenerMTA, "local name = 'a'\nlocal deps = { forward = { name } }\nfunction handle(mail, corbie) end", 2, 28, "string literals"},
		{"global assignment", mailfacts.ListenerMTA, "counter = 0\nfunction handle(mail, corbie) end", 1, 0, "assignment to global 'counter'"},
		{"missing handle", mailfacts.ListenerMTA, "local function handle(mail, corbie) end", 0, 0, "must define function handle"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report := validateSource(t, tc.source, tc.listenerType, stubResolver{})
			if report.Valid() || report.Bytecode != nil {
				t.Fatalf("report is valid; want an error containing %q", tc.contains)
			}
			for _, diagnostic := range report.Diagnostics {
				if diagnostic.Severity == SeverityError && strings.Contains(diagnostic.Message, tc.contains) {
					if diagnostic.Line != tc.line || diagnostic.Column != tc.column {
						t.Fatalf("diagnostic %+v at %d:%d, want %d:%d", diagnostic, diagnostic.Line, diagnostic.Column, tc.line, tc.column)
					}
					return
				}
			}
			t.Fatalf("diagnostics %+v do not contain %q", report.Diagnostics, tc.contains)
		})
	}
}

func TestValidateRefusesALiteralHTTPTimeoutAboveTheMaximum(t *testing.T) {
	source := "local deps = { endpoint = { 'hook' } }\nfunction handle(mail, corbie)\n  corbie.http{ ref = 'hook', timeout_ms = 900 }\nend"
	report := validateSource(t, source, mailfacts.ListenerMTA, stubResolver{})
	if report.Valid() || report.Bytecode != nil {
		t.Fatalf("report is valid; want a timeout diagnostic: %+v", report.Diagnostics)
	}
	requireDiagnostic(t, report, "timeout_ms is 900", 3)

	atLimit := strings.Replace(source, "900", "800", 1)
	valid := validateSource(t, atLimit, mailfacts.ListenerMTA, stubResolver{})
	if !valid.Valid() {
		t.Fatalf("timeout_ms = 800 diagnostics: %+v", valid.Diagnostics)
	}

	computed := strings.Replace(source, "timeout_ms = 900", `timeout_ms = tonumber("900")`, 1)
	computedReport := validateSource(t, computed, mailfacts.ListenerMTA, stubResolver{})
	if !computedReport.Valid() {
		t.Fatalf("computed timeout_ms diagnostics: %+v", computedReport.Diagnostics)
	}
}

func requireDiagnostic(t *testing.T, report *Report, contains string, line int) {
	t.Helper()
	for _, diagnostic := range report.Diagnostics {
		if diagnostic.Severity == SeverityError && strings.Contains(diagnostic.Message, contains) {
			if diagnostic.Line != line {
				t.Fatalf("diagnostic %+v at line %d, want %d", diagnostic, diagnostic.Line, line)
			}
			return
		}
	}
	t.Fatalf("diagnostics %+v do not contain %q", report.Diagnostics, contains)
}

func TestValidateWarnsOnUnboundedLoop(t *testing.T) {
	report := validateSource(t, "function handle(mail, corbie)\n  while true do\n    corbie.log('x')\n  end\nend", mailfacts.ListenerMTA, nil)
	if !report.Valid() || len(report.Diagnostics) != 1 || report.Diagnostics[0].Severity != SeverityWarning || report.Diagnostics[0].Line != 2 {
		t.Fatalf("diagnostics = %+v, want one warning at line 2", report.Diagnostics)
	}
	bounded := validateSource(t, "function handle(mail, corbie)\n  while true do\n    if mail.message then break end\n  end\nend", mailfacts.ListenerMTA, nil)
	if len(bounded.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v, want none for a loop with break", bounded.Diagnostics)
	}
}

func TestValidateResolvesManifest(t *testing.T) {
	source := "local deps = {\n  relay = { 'internal-mailhub' },\n  forward = { 'unverified' },\n}\nfunction handle(mail, corbie) end"
	report := validateSource(t, source, mailfacts.ListenerMTA, stubResolver{invalid: map[string]bool{"unverified": true}})
	if report.Valid() {
		t.Fatal("report is valid despite an unverified forward destination")
	}
	if d := report.Diagnostics[0]; d.Line != 3 || !strings.Contains(d.Message, "not verified") {
		t.Fatalf("diagnostic = %+v", d)
	}

	ok := validateSource(t, "local deps = { pool = { 'vip' }, sets = { 'a', 'b' } }\nfunction handle(mail, corbie) end", mailfacts.ListenerSubmission, stubResolver{})
	if !ok.Valid() || ok.Dependencies.PoolIDs["vip"] == "" || len(ok.Dependencies.Names[DepSets]) != 2 {
		t.Fatalf("report = %+v", ok)
	}
	if len(ok.SourceSHA256) != 64 || ok.SchemaVersion != mailfacts.SchemaV1 {
		t.Fatalf("report metadata = %+v", ok)
	}
}

// TestProposalExamplesValidate keeps every example in the design document
// and the concept document publishable.
func TestProposalExamplesValidate(t *testing.T) {
	examples := []struct {
		name, listenerType, source string
	}{
		{"submission default", mailfacts.ListenerSubmission, `function handle(mail, corbie)
  return corbie.deliver:shared()
end`},
		{"dedicated for set", mailfacts.ListenerSubmission, `local deps = { pool = { "vip-outbound" }, sets = { "vip" } }
function handle(mail, corbie)
  if corbie.sets:any("vip", mail.envelope.rcpt_to) then
    return corbie.deliver:dedicated{ pool = "vip-outbound" }
  end
end`},
		{"smarthost by cidr", mailfacts.ListenerSubmission, `local deps = { relay = { "gateway" } }
function handle(mail, corbie)
  if corbie.cidr:contains(mail.session.remote_addr, "203.0.113.0/24") then
    return corbie.deliver:smarthost{ ref = "gateway" }
  end
end`},
		{"three priority chain", mailfacts.ListenerSubmission, `local deps = { relay = { "gateway" } }
function handle(mail, corbie)
  local partner = corbie.addr:domain(mail.envelope.mail_from) == "partner.example"
  if partner then
    corbie.header:set("X-Partner", "true")
  end
  if mail.listener.stream == "transactional" and partner then
    return corbie.deliver:smarthost{ ref = "gateway" }
  end
  if mail.from.count == 0 then
    return corbie.reject{ text = "message must carry a From header" }
  end
end`},
		{"transaction-wide", mailfacts.ListenerSubmission, `local deps = {
  pool = { "vip-outbound" },
  sets = { "vip-recipients", "marketing-recipients", "suppressed" },
}

function handle(mail, corbie)
  local dedicated, marketing, suppressed = false, false, 0
  for _, rcpt in ipairs(mail.envelope.rcpt_to) do
    if corbie.sets:contains("vip-recipients", rcpt) then dedicated = true end
    if corbie.sets:contains("marketing-recipients", rcpt) then marketing = true end
    if corbie.sets:contains("suppressed", rcpt) then suppressed = suppressed + 1 end
  end
  if suppressed == #mail.envelope.rcpt_to then
    return corbie.reject{ text = "all recipients are suppressed" }
  end
  if marketing and not mail.headers:get("list-unsubscribe") then
    corbie.header:set("List-Unsubscribe", "<mailto:unsubscribe@" .. mail.sender.domain .. ">")
  end
  if dedicated then
    return corbie.deliver:dedicated{ pool = "vip-outbound" }
  end
end`},
		{"decision point", mailfacts.ListenerMTA, `local deps = {
  endpoint = { "risk-check" },
  storage  = { "quarantine" },
  forward  = { "inbox" },
  relay    = { "internal-mailhub" },
  sets     = { "known-correspondents" },
}

function handle(mail, corbie)
  if not corbie.sets:contains("known-correspondents", mail.envelope.mail_from)
     and not mail.auth.dmarc.aligned_dkim_pass then
    local r = corbie.http{
      ref = "risk-check",
      body = corbie.json:encode{ from = mail.envelope.mail_from, rcpt = mail.envelope.rcpt },
      timeout_ms = 200,
    }
    if r.error ~= nil then
      return corbie.defer{ text = "sender verification unavailable, retry later" }
    end
    if r.json.verdict == "reject" then
      return corbie.reject{ text = "sender is not permitted to mail this domain" }
    end
    if r.json.verdict == "quarantine" then
      corbie.archive:s3{ ref = "quarantine", key = "quarantine/" .. mail.message.ref .. ".eml" }
      return corbie.drop{ reason = "quarantined by risk service" }
    end
  end
  corbie.forward:smtp{ ref = "inbox" }
  return corbie.relay:smtp{ ref = "internal-mailhub" }
end`},
		{"policy table", mailfacts.ListenerMTA, `local deps = { forward = { "partner-inbox", "legacy-inbox", "compliance" } }

local routes = {
  ["partners.example"]   = { forward = "partner-inbox", tag = "partner" },
  ["legacy.example.net"] = { forward = "legacy-inbox", tag = "legacy" },
}

function handle(mail, corbie)
  local domain = corbie.addr:domain(mail.envelope.mail_from)
  local rule = routes[domain]
  if rule == nil and domain:match("%.gov%.example$") then
    rule = { forward = "compliance", tag = "gov" }
  end
  if rule ~= nil then
    corbie.header:set("X-Corbie-Segment", rule.tag)
    corbie.forward:smtp{ ref = rule.forward }
  end
end`},
		{"template selection", mailfacts.ListenerMTA, `local deps = { template = { "out-of-office-en-v3", "out-of-office-de-v2", "out-of-office-es-v1" } }

local templates = {
  en = "out-of-office-en-v3",
  de = "out-of-office-de-v2",
  es = "out-of-office-es-v1",
}

function handle(mail, corbie)
  local lang = mail.headers:get("content-language") or "en"
  return corbie.reply{ template = templates[lang:sub(1, 2)] or "out-of-office-en-v3" }
end`},
		{"body aware", mailfacts.ListenerMTA, `function handle(mail, corbie)
  local text = mail.body:text(8192)
  if text ~= nil and text:find("unsubscribe", 1, true) then
    corbie.header:set("X-Corbie-List-Unsubscribe-Present", "1")
  end
end`},
		{"logging", mailfacts.ListenerMTA, `function handle(mail, corbie)
  corbie.log("received " .. mail.message.size_bytes .. " bytes from " .. mail.sender.domain)
  if mail.verdicts.has_malware then
    corbie.log("malware: " .. table.concat(mail.verdicts.malware_names, ","))
    return corbie.drop{ reason = "malware" }
  end
end`},
	}
	for _, example := range examples {
		t.Run(example.name, func(t *testing.T) {
			report := validateSource(t, example.source, example.listenerType, stubResolver{})
			if !report.Valid() {
				t.Fatalf("diagnostics: %+v", report.Diagnostics)
			}
			for _, diagnostic := range report.Diagnostics {
				t.Errorf("unexpected diagnostic %+v", diagnostic)
			}
		})
	}
}

func TestUsesBodyIgnoresCommentsAndStrings(t *testing.T) {
	cases := []struct {
		source string
		use    bool
	}{
		{`function handle(mail, corbie) local t = mail.body:text(8) end`, true},
		{`function handle(mail, corbie) local a = mail.body:attachments() end`, true},
		{`function handle(mail, corbie) local l = mail["body"]:links() end`, true},
		{`function handle(m, corbie) local t = m.body:text(8) end`, true},
		{`function handle(m, corbie) local x = m; local t = x.body:text(8) end`, true},
		{`function handle(mail, corbie) local x = mail; local y = x; local t = y.body:text(8) end`, true},
		{`function handle(m, corbie) local x; x = m; local t = x.body:text(8) end`, true},
		{`function handle(m, corbie) local x = (m); local t = (x).body:text(8) end`, true},
		{`function handle(mail, corbie) local t = (mail).body:text(8) end`, true},
		{`function handle(mail, corbie) local t = ((mail)).body:text(8) end`, true},
		{`function handle(m, corbie) local x = m; local l = x["body"]:links() end`, true},
		{`function handle(mail, corbie) local b = mail.body; local t = b:text(8) end`, true},
		{`function handle(mail, corbie) local s = "mail.body:text(8)" end`, false},
		{`function handle(mail, corbie) local s = "(mail).body:text(8)" end`, false},
		{`function handle(mail, corbie) -- mail.body:links()
end`, false},
		{`function handle(mail, corbie) --[[ mail.body:text(8) ]] end`, false},
		{`function handle(mail, corbie) local x = other.mail.body end`, false},
		{`function handle(m, corbie) local x = other.m.body end`, false},
		{`function handle(mail, corbie) local x = other; local y = x.body end`, false},
		{`function handle(mail, corbie) local x = mail.message end`, false},
	}
	for _, tc := range cases {
		got, err := UsesBody(tc.source)
		if err != nil {
			t.Fatalf("UsesBody(%q): %v", tc.source, err)
		}
		if got != tc.use {
			t.Errorf("UsesBody(%q) = %v, want %v", tc.source, got, tc.use)
		}
	}
}

func TestLexerHandlesStringsAndComments(t *testing.T) {
	tokens, err := lexLua("--[==[ corbie.exec() ]==]\nlocal s = [[corbie.exec]] -- corbie.exec\nlocal t = 'a\\'b'")
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range tokens {
		if tok.kind == tokName && tok.text == "exec" {
			t.Fatalf("lexer surfaced a name from a comment or string: %+v", tok)
		}
	}
	if last := tokens[len(tokens)-1]; last.kind != tokString || last.text != "a'b" || last.line != 3 {
		t.Fatalf("last token = %+v", last)
	}
}
