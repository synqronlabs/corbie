// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package luabox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

type mapHost struct {
	facts map[string]any
	calls []string
}

func (h *mapHost) Fact(path string) (any, bool) {
	value, ok := h.facts[path]
	return value, ok
}

func (h *mapHost) Call(_ context.Context, op string, args []any) (any, error) {
	h.calls = append(h.calls, op)
	switch op {
	case "echo":
		return args, nil
	case "fail":
		return nil, errors.New("host refused")
	case "big":
		return strings.Repeat("x", 100_000), nil
	}
	return nil, fmt.Errorf("unknown op %q", op)
}

func mtaHost() *mapHost {
	return &mapHost{facts: map[string]any{
		"listener": map[string]any{"type": "mta"},
		"message":  map[string]any{"subject": "hello", "size_bytes": int64(42)},
		"envelope": map[string]any{"mail_from": "a@example.com", "rcpt_to": []any{"b@example.net"}},
		"headers":  []any{[]any{"Subject", "hello"}, []any{"X-Tag", "one"}, []any{"x-tag", "two"}},
	}}
}

func compile(t *testing.T, engine *Engine, source string) *Program {
	t.Helper()
	bytecode, err := engine.Compile(context.Background(), source)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return engine.NewProgram(bytecode)
}

func run(t *testing.T, program *Program, host Host, timeout time.Duration) (*Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return program.Run(ctx, host)
}

func TestRunStagesIntentsAndLogs(t *testing.T) {
	engine := newTestEngine(t)
	program := compile(t, engine, `
function handle(mail, corbie)
  corbie.log("subject " .. mail.message.subject)
  corbie.log(#mail.envelope.rcpt_to)
  corbie.header:set("X-Seen", mail.headers:get("x-tag"))
  if mail.message.size_bytes > 10 then
    return corbie.drop{ reason = "big" }
  end
end`)
	result, err := run(t, program, mtaHost(), time.Second)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	output := result.Output.(map[string]any)
	terminal := output["terminal"].(map[string]any)
	if terminal["kind"] != "drop" || terminal["reason"] != "big" {
		t.Fatalf("terminal = %#v", terminal)
	}
	intents := output["intents"].([]any)
	if len(intents) != 1 || intents[0].(map[string]any)["value"] != "one" {
		t.Fatalf("intents = %#v", intents)
	}
	if strings.Join(result.Logs, "|") != "subject hello|1" {
		t.Fatalf("logs = %q", result.Logs)
	}
}

func TestPooledRunsShareNoState(t *testing.T) {
	engine := newTestEngine(t)
	program := compile(t, engine, `
local counter = 0
local staged = {}
function handle(mail, corbie)
  counter = counter + 1
  staged[#staged + 1] = "x"
  corbie.log(counter .. ":" .. #staged)
end`)
	for i := range 3 {
		result, err := run(t, program, mtaHost(), time.Second)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if got := strings.Join(result.Logs, ""); got != "1:1" {
			t.Fatalf("run %d logs = %q, want state reset", i, got)
		}
	}

	// Shared library tables are read-only, so they cannot carry state.
	program = compile(t, engine, `function handle(mail, corbie) string.leak = 1 end`)
	if _, err := run(t, program, mtaHost(), time.Second); err == nil {
		t.Fatal("writing the string library succeeded")
	}
}

func TestSyntaxErrorCarriesLine(t *testing.T) {
	engine := newTestEngine(t)
	_, err := engine.Compile(context.Background(), "function handle(mail, corbie)\n  if then\nend")
	var fault *FaultError
	if !errors.As(err, &fault) || fault.Kind != FaultSyntax || fault.Line != 2 {
		t.Fatalf("Compile error = %v, want syntax fault at line 2", err)
	}
}

func TestSourceCap(t *testing.T) {
	engine := newTestEngine(t)
	_, err := engine.Compile(context.Background(), strings.Repeat(" ", MaxSourceBytes+1))
	var fault *FaultError
	if !errors.As(err, &fault) {
		t.Fatalf("Compile error = %v, want fault", err)
	}
}

// TestAdversarialCorpus proves the budgets: every script here must fault
// without affecting the process, and the program must keep serving.
func TestAdversarialCorpus(t *testing.T) {
	engine := newTestEngine(t)
	cases := []struct {
		name   string
		source string
		kinds  []FaultKind
	}{
		{"infinite loop", `function handle(mail, corbie) while true do end end`, []FaultKind{FaultDeadline}},
		// Unbounded recursion grows the instance's linear memory towards the
		// 8 MiB cap and also consumes wall clock, so which budget fires first
		// depends on how fast the interpreter runs. Both are a legitimate
		// stop; the memory cap is proven deterministically by the allocation
		// cases below.
		{"deep recursion", `local function f(n) return f(n + 1) + 1 end function handle(mail, corbie) f(1) end`, []FaultKind{FaultMemory, FaultDeadline}},
		{"string doubling", `function handle(mail, corbie) local s = "x" while true do s = s .. s end end`, []FaultKind{FaultMemory}},
		{"large table", `function handle(mail, corbie) local t = {} for i = 1, 1e9 do t[i] = i end end`, []FaultKind{FaultMemory}},
		{"string.rep", `function handle(mail, corbie) local s = string.rep("x", 1 << 30) end`, []FaultKind{FaultMemory}},
		{"pathological pattern", `function handle(mail, corbie) local s = string.rep("a", 4000) .. "b" while true do s:find(string.rep("a*", 200) .. "c") end end`, []FaultKind{FaultRuntime}},
		{"backtracking pattern", `function handle(mail, corbie) local s = string.rep("a", 30) while true do s:find(string.rep("a?", 30) .. string.rep("a", 30) .. "b") end end`, []FaultKind{FaultDeadline}},
		{"self-referential table", `function handle(mail, corbie) local t = {} t.t = t corbie.json:encode(t) end`, []FaultKind{FaultRuntime}},
		{"host call in a loop", `function handle(mail, corbie) while true do corbie.log("x") end end`, []FaultKind{FaultDeadline}},
		{"host error at call site", "function handle(mail, corbie)\n  corbie.addr:domain(\"a@b.example\")\nend", []FaultKind{FaultRuntime}},
		{"error object table", `function handle(mail, corbie) error({}) end`, []FaultKind{FaultRuntime}},
		{"global assignment", `function handle(mail, corbie) leaked = 1 end`, []FaultKind{FaultRuntime}},
		{"undefined global", `function handle(mail, corbie) return os.time() end`, []FaultKind{FaultRuntime}},
		{"no pcall", `function handle(mail, corbie) pcall(error, "x") end`, []FaultKind{FaultRuntime}},
		{"no load", `function handle(mail, corbie) load("return 1")() end`, []FaultKind{FaultRuntime}},
		{"no string.dump", `function handle(mail, corbie) string.dump(handle) end`, []FaultKind{FaultRuntime}},
		{"no math.random", `function handle(mail, corbie) math.random() end`, []FaultKind{FaultRuntime}},
		{"string metatable hidden", `function handle(mail, corbie) getmetatable("").__index.x = 1 end`, []FaultKind{FaultRuntime}},
		{"mail read-only", `function handle(mail, corbie) mail.message.subject = "x" end`, []FaultKind{FaultRuntime}},
		{"second terminal", `function handle(mail, corbie) corbie.drop{} corbie.reject{} end`, []FaultKind{FaultRuntime}},
		{"wrong listener", `function handle(mail, corbie) corbie.deliver:shared() end`, []FaultKind{FaultRuntime}},
		{"missing colon", `function handle(mail, corbie) corbie.header.set("X-A", "1") end`, []FaultKind{FaultRuntime}},
		{"unknown corbie member", `function handle(mail, corbie) corbie.exec("rm") end`, []FaultKind{FaultRuntime}},
		{"log a table", `function handle(mail, corbie) corbie.log({}) end`, []FaultKind{FaultRuntime}},
	}
	// A case whose allocations are cheap per step needs longer on a loaded
	// machine, or the deadline fires before the memory cap it proves.
	budgets := map[string]time.Duration{"large table": 2 * time.Second}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			program := compile(t, engine, tc.source)
			budget := budgets[tc.name]
			if budget <= 0 {
				budget = 300 * time.Millisecond
			}
			startedAt := time.Now()
			_, err := run(t, program, mtaHost(), budget)
			var fault *FaultError
			if !errors.As(err, &fault) {
				t.Fatalf("Run error = %v, want one of %v faults", err, tc.kinds)
			}
			if !slices.Contains(tc.kinds, fault.Kind) {
				t.Fatalf("fault = %v, want one of kinds %v", fault, tc.kinds)
			}
			if elapsed := time.Since(startedAt); elapsed > max(2*time.Second, budget+time.Second) {
				t.Fatalf("fault took %s; budgets did not stop the script", elapsed)
			}
		})
	}

	// The engine keeps serving after the corpus.
	program := compile(t, engine, `function handle(mail, corbie) corbie.log("alive") end`)
	result, err := run(t, program, mtaHost(), time.Second)
	if err != nil || len(result.Logs) != 1 {
		t.Fatalf("engine unhealthy after corpus: %v %v", result, err)
	}
}

func TestLogCapsAndEscaping(t *testing.T) {
	engine := newTestEngine(t)
	program := compile(t, engine, `
function handle(mail, corbie)
  corbie.log("line\r\nforged: yes")
  corbie.log(string.rep("y", 1000))
  for i = 1, 20 do corbie.log("n" .. i) end
end`)
	result, err := run(t, program, mtaHost(), time.Second)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(result.Logs) != MaxLogLines+1 || result.Logs[MaxLogLines] != LogLimitMarker {
		t.Fatalf("logs = %q, want %d lines and the limit marker", result.Logs, MaxLogLines)
	}
	if result.Logs[0] != `line\r\nforged: yes` {
		t.Fatalf("log[0] = %q, want escaped CRLF", result.Logs[0])
	}
	if len(result.Logs[1]) != MaxLogLineBytes {
		t.Fatalf("log[1] has %d bytes, want %d", len(result.Logs[1]), MaxLogLineBytes)
	}
}

func TestFaultKeepsLogsWritten(t *testing.T) {
	engine := newTestEngine(t)
	program := compile(t, engine, "function handle(mail, corbie)\n  corbie.log('before')\n  error('boom')\nend")
	result, err := run(t, program, mtaHost(), time.Second)
	var fault *FaultError
	if !errors.As(err, &fault) || fault.Line != 3 || fault.Message != "boom" {
		t.Fatalf("Run error = %v, want runtime fault at line 3", err)
	}
	if result == nil || len(result.Logs) != 1 || result.Logs[0] != "before" {
		t.Fatalf("logs = %v, want the line written before the fault", result)
	}
}

func TestHostCallsAndPendingResults(t *testing.T) {
	engine := newTestEngine(t)
	program := compile(t, engine, `
function handle(mail, corbie)
  corbie.log(tostring(corbie.addr:domain("Someone@Example.COM")))
end`)
	host := &mapHost{facts: mtaHost().facts}
	host.facts["listener"] = map[string]any{"type": "mta"}
	_, err := run(t, program, &echoAddrHost{mapHost: host}, time.Second)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	// A host value larger than the guest's buffer arrives through the
	// pending path intact.
	bigHost := &bigFactHost{mapHost: mtaHost()}
	program = compile(t, engine, `function handle(mail, corbie) corbie.log(#mail.message.subject) end`)
	result, err := run(t, program, bigHost, time.Second)
	if err != nil {
		t.Fatalf("Run big: %v", err)
	}
	if result.Logs[0] != "100000" {
		t.Fatalf("logs = %q, want 100000", result.Logs)
	}
}

type echoAddrHost struct{ *mapHost }

func (h *echoAddrHost) Call(_ context.Context, op string, args []any) (any, error) {
	if op == "addr.domain" {
		return strings.ToLower(strings.SplitN(args[0].(string), "@", 2)[1]), nil
	}
	return nil, errors.New("unexpected")
}

type bigFactHost struct{ *mapHost }

func (h *bigFactHost) Fact(path string) (any, bool) {
	if path == "message" {
		return map[string]any{"subject": strings.Repeat("s", 100_000)}, true
	}
	return h.mapHost.Fact(path)
}

func TestValidateRequiresHandle(t *testing.T) {
	engine := newTestEngine(t)
	program := compile(t, engine, `local x = 1`)
	_, err := program.Validate(context.Background(), nil)
	var fault *FaultError
	if !errors.As(err, &fault) || !strings.Contains(fault.Message, "handle") {
		t.Fatalf("Validate error = %v, want missing handle", err)
	}
}

func TestValueRoundTrip(t *testing.T) {
	in := map[string]any{"a": []any{int64(1), 2.5, "x", true, nil}, "b": map[string]any{"c": false}}
	data, err := Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(out) != fmt.Sprint(in) {
		t.Fatalf("round trip = %v, want %v", out, in)
	}
	if _, err := Decode(append(data, 'z')); err == nil {
		t.Fatal("Decode accepted trailing bytes")
	}
}

func BenchmarkFactOnlyInvocation(b *testing.B) {
	engine := newTestEngine(b)
	bytecode, err := engine.Compile(context.Background(), `
function handle(mail, corbie)
  if mail.verdicts and mail.verdicts.is_spam then return corbie.reject{} end
  if mail.envelope.mail_from == "" then return corbie.drop{} end
  corbie.header:set("X-Route", mail.listener.type)
end`)
	if err != nil {
		b.Fatal(err)
	}
	program := engine.NewProgram(bytecode)
	host := mtaHost()
	host.facts["verdicts"] = map[string]any{"is_spam": false}
	b.ResetTimer()
	for b.Loop() {
		if _, err := program.Run(context.Background(), host); err != nil {
			b.Fatal(err)
		}
	}
}
