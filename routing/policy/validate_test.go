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
		{"syntax", mailfacts.ListenerMTA, "function handle(mail, mx)\n  if then\nend", 2, 0, "unexpected symbol"},
		{"unknown member", mailfacts.ListenerMTA, "function handle(mail, mx)\n  mx.exec()\nend", 2, 6, `mx has no member "exec"`},
		{"unknown method", mailfacts.ListenerMTA, "function handle(mail, mx)\n  mx.header:put('a', 'b')\nend", 2, 13, `no method "put"`},
		{"dot call", mailfacts.ListenerMTA, "function handle(mail, mx)\n  mx.header.set('X-A', 'b')\nend", 2, 12, "colon"},
		{"wrong listener", mailfacts.ListenerMTA, "function handle(mail, mx)\n  return mx.deliver:shared()\nend", 2, 13, "not available on mta"},
		{"wrong listener submission", mailfacts.ListenerSubmission, "function handle(mail, mx)\n  mx.forward:smtp{ ref = 'a' }\nend", 2, 6, "not available on submission"},
		{"missing deps kind", mailfacts.ListenerMTA, "function handle(mail, mx)\n  mx.forward:smtp{ ref = 'a' }\nend", 2, 6, "needs deps.forward"},
		{"undeclared literal", mailfacts.ListenerMTA, "local deps = { forward = { 'a' } }\nfunction handle(mail, mx)\n  mx.forward:smtp{ ref = 'b' }\nend", 3, 26, `forward "b" is not declared`},
		{"undeclared set", mailfacts.ListenerMTA, "local deps = { sets = { 'a' } }\nfunction handle(mail, mx)\n  mx.sets:contains('b', 'x@y.example')\nend", 3, 20, `recipient set "b"`},
		{"protected header", mailfacts.ListenerSubmission, "function handle(mail, mx)\n  mx.header:set('Message-ID', 'x')\nend", 2, 17, "protected"},
		{"singleton append", mailfacts.ListenerSubmission, "function handle(mail, mx)\n  mx.header:append('Subject', 'x')\nend", 2, 20, "only once"},
		{"unknown deps kind", mailfacts.ListenerMTA, "local deps = { mailbox = { 'a' } }\nfunction handle(mail, mx) end", 1, 16, `unknown kind "mailbox"`},
		{"computed deps", mailfacts.ListenerMTA, "local name = 'a'\nlocal deps = { forward = { name } }\nfunction handle(mail, mx) end", 2, 28, "string literals"},
		{"global assignment", mailfacts.ListenerMTA, "counter = 0\nfunction handle(mail, mx) end", 1, 0, "assignment to global 'counter'"},
		{"missing handle", mailfacts.ListenerMTA, "local function handle(mail, mx) end", 0, 0, "must define function handle"},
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

func TestValidateWarnsOnUnboundedLoop(t *testing.T) {
	report := validateSource(t, "function handle(mail, mx)\n  while true do\n    mx.log('x')\n  end\nend", mailfacts.ListenerMTA, nil)
	if !report.Valid() || len(report.Diagnostics) != 1 || report.Diagnostics[0].Severity != SeverityWarning || report.Diagnostics[0].Line != 2 {
		t.Fatalf("diagnostics = %+v, want one warning at line 2", report.Diagnostics)
	}
	bounded := validateSource(t, "function handle(mail, mx)\n  while true do\n    if mail.message then break end\n  end\nend", mailfacts.ListenerMTA, nil)
	if len(bounded.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v, want none for a loop with break", bounded.Diagnostics)
	}
}

func TestValidateResolvesManifest(t *testing.T) {
	source := "local deps = {\n  relay = { 'internal-mailhub' },\n  forward = { 'unverified' },\n}\nfunction handle(mail, mx) end"
	report := validateSource(t, source, mailfacts.ListenerMTA, stubResolver{invalid: map[string]bool{"unverified": true}})
	if report.Valid() {
		t.Fatal("report is valid despite an unverified forward destination")
	}
	if d := report.Diagnostics[0]; d.Line != 3 || !strings.Contains(d.Message, "not verified") {
		t.Fatalf("diagnostic = %+v", d)
	}

	ok := validateSource(t, "local deps = { pool = { 'vip' }, sets = { 'a', 'b' } }\nfunction handle(mail, mx) end", mailfacts.ListenerSubmission, stubResolver{})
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
		{"submission default", mailfacts.ListenerSubmission, `function handle(mail, mx)
  return mx.deliver:shared()
end`},
		{"dedicated for set", mailfacts.ListenerSubmission, `local deps = { pool = { "vip-outbound" }, sets = { "vip" } }
function handle(mail, mx)
  if mx.sets:any("vip", mail.envelope.rcpt_to) then
    return mx.deliver:dedicated{ pool = "vip-outbound" }
  end
end`},
		{"smarthost by cidr", mailfacts.ListenerSubmission, `local deps = { relay = { "gateway" } }
function handle(mail, mx)
  if mx.cidr:contains(mail.session.remote_addr, "203.0.113.0/24") then
    return mx.deliver:smarthost{ ref = "gateway" }
  end
end`},
		{"three priority chain", mailfacts.ListenerSubmission, `local deps = { relay = { "gateway" } }
function handle(mail, mx)
  local partner = mx.addr:domain(mail.envelope.mail_from) == "partner.example"
  if partner then
    mx.header:set("X-Partner", "true")
  end
  if mail.listener.stream == "transactional" and partner then
    return mx.deliver:smarthost{ ref = "gateway" }
  end
  if mail.from.count == 0 then
    return mx.reject{ text = "message must carry a From header" }
  end
end`},
		{"transaction-wide", mailfacts.ListenerSubmission, `local deps = {
  pool = { "vip-outbound" },
  sets = { "vip-recipients", "marketing-recipients", "suppressed" },
}

function handle(mail, mx)
  local dedicated, marketing, suppressed = false, false, 0
  for _, rcpt in ipairs(mail.envelope.rcpt_to) do
    if mx.sets:contains("vip-recipients", rcpt) then dedicated = true end
    if mx.sets:contains("marketing-recipients", rcpt) then marketing = true end
    if mx.sets:contains("suppressed", rcpt) then suppressed = suppressed + 1 end
  end
  if suppressed == #mail.envelope.rcpt_to then
    return mx.reject{ text = "all recipients are suppressed" }
  end
  if marketing and not mail.headers:get("list-unsubscribe") then
    mx.header:set("List-Unsubscribe", "<mailto:unsubscribe@" .. mail.sender.domain .. ">")
  end
  if dedicated then
    return mx.deliver:dedicated{ pool = "vip-outbound" }
  end
end`},
		{"decision point", mailfacts.ListenerMTA, `local deps = {
  endpoint = { "risk-check" },
  storage  = { "quarantine" },
  forward  = { "inbox" },
  relay    = { "internal-mailhub" },
  sets     = { "known-correspondents" },
}

function handle(mail, mx)
  if not mx.sets:contains("known-correspondents", mail.envelope.mail_from)
     and not mail.auth.dmarc.aligned_dkim_pass then
    local r = mx.http{
      ref = "risk-check",
      body = mx.json:encode{ from = mail.envelope.mail_from, rcpt = mail.envelope.rcpt },
      timeout_ms = 200,
    }
    if r.error ~= nil then
      return mx.defer{ text = "sender verification unavailable, retry later" }
    end
    if r.json.verdict == "reject" then
      return mx.reject{ text = "sender is not permitted to mail this domain" }
    end
    if r.json.verdict == "quarantine" then
      mx.archive:s3{ ref = "quarantine", key = "quarantine/" .. mail.message.ref .. ".eml" }
      return mx.drop{ reason = "quarantined by risk service" }
    end
  end
  mx.forward:smtp{ ref = "inbox" }
  return mx.relay:smtp{ ref = "internal-mailhub" }
end`},
		{"policy table", mailfacts.ListenerMTA, `local deps = { forward = { "partner-inbox", "legacy-inbox", "compliance" } }

local routes = {
  ["partners.example"]   = { forward = "partner-inbox", tag = "partner" },
  ["legacy.example.net"] = { forward = "legacy-inbox", tag = "legacy" },
}

function handle(mail, mx)
  local domain = mx.addr:domain(mail.envelope.mail_from)
  local rule = routes[domain]
  if rule == nil and domain:match("%.gov%.example$") then
    rule = { forward = "compliance", tag = "gov" }
  end
  if rule ~= nil then
    mx.header:set("X-MXR-Segment", rule.tag)
    mx.forward:smtp{ ref = rule.forward }
  end
end`},
		{"template selection", mailfacts.ListenerMTA, `local deps = { template = { "out-of-office-en-v3", "out-of-office-de-v2", "out-of-office-es-v1" } }

local templates = {
  en = "out-of-office-en-v3",
  de = "out-of-office-de-v2",
  es = "out-of-office-es-v1",
}

function handle(mail, mx)
  local lang = mail.headers:get("content-language") or "en"
  return mx.reply{ template = templates[lang:sub(1, 2)] or "out-of-office-en-v3" }
end`},
		{"body aware", mailfacts.ListenerMTA, `function handle(mail, mx)
  local text = mail.body:text(8192)
  if text ~= nil and text:find("unsubscribe", 1, true) then
    mx.header:set("X-MXR-List-Unsubscribe-Present", "1")
  end
end`},
		{"logging", mailfacts.ListenerMTA, `function handle(mail, mx)
  mx.log("received " .. mail.message.size_bytes .. " bytes from " .. mail.sender.domain)
  if mail.verdicts.has_malware then
    mx.log("malware: " .. table.concat(mail.verdicts.malware_names, ","))
    return mx.drop{ reason = "malware" }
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

func TestLexerHandlesStringsAndComments(t *testing.T) {
	tokens, err := lexLua("--[==[ mx.exec() ]==]\nlocal s = [[mx.exec]] -- mx.exec\nlocal t = 'a\\'b'")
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
