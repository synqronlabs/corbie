// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/textproto"
	"regexp"
	"slices"
	"strings"

	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/actionvalidation"
	"corbie.sh/routing/luabox"
)

// Diagnostic severities.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

// Diagnostic is one save-time finding with a source location, so an author
// can fix code in an editor. Column is 0 when only the line is known.
type Diagnostic struct {
	Severity string `json:"severity"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Message  string `json:"message"`
	Hint     string `json:"hint,omitempty"`
}

// Report is the result of validating one draft revision.
type Report struct {
	// Bytecode is the compiled chunk; it is nil when any error was found.
	Bytecode      []byte
	SourceSHA256  string
	SchemaVersion string
	Dependencies  Dependencies
	Diagnostics   []Diagnostic
}

// Valid reports whether the draft has no error diagnostics.
func (r *Report) Valid() bool {
	for _, diagnostic := range r.Diagnostics {
		if diagnostic.Severity == SeverityError {
			return false
		}
	}
	return true
}

func (r *Report) add(severity string, line, column int, message, hint string) {
	r.Diagnostics = append(r.Diagnostics, Diagnostic{Severity: severity, Line: line, Column: column, Message: message, Hint: hint})
}

// ErrResourceInvalid marks a resolver result that is the author's to fix: an
// unknown, inactive, unverified, or unleased resource. Its message is shown
// to the tenant. Any other resolver error is an infrastructure failure.
var ErrResourceInvalid = errors.New("resource is not usable")

// Resolver resolves one declared dependency for the tenant that owns the
// listener. It returns the resolved identifier (the leased pool ID for
// DepPool, otherwise the resource ID) and must apply the check the matching
// effect carries: a forward destination must be verified, an auto-reply
// template active with a DKIM-verified exact From domain, a pool leased to
// the tenant with a matching stream type.
type Resolver interface {
	Resolve(ctx context.Context, kind DepKind, name string) (string, error)
}

var depNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// corbieMembers lists the corbie namespace: members with methods require a colon
// call; nil means a plain function.
var corbieMembers = map[string][]string{
	"header":     {"set", "append", "remove"},
	"recipients": {"add"},
	"archive":    {"s3"},
	"forward":    {"smtp"},
	"deliver":    {"shared", "dedicated", "smarthost"},
	"relay":      {"smtp"},
	"sets":       {"contains", "any"},
	"cidr":       {"contains"},
	"addr":       {"domain", "local", "normalize"},
	"text":       {"slugify", "matches"},
	"hash":       {"sha256_hex"},
	"json":       {"encode", "decode"},
	"reply":      nil,
	"drop":       nil,
	"reject":     nil,
	"defer":      nil,
	"http":       nil,
	"log":        nil,
}

// effectKinds maps an corbie member (and method) to its effect kind.
var effectKinds = map[string]Kind{
	"header.set": KindHeaderSet, "header.append": KindHeaderAppend, "header.remove": KindHeaderRemove,
	"recipients.add": KindRecipientAdd, "archive.s3": KindArchiveS3, "forward.smtp": KindForwardSMTP,
	"deliver.shared": KindDeliverShared, "deliver.dedicated": KindDeliverDedicated, "deliver.smarthost": KindDeliverSmarthost,
	"relay.smtp": KindRelaySMTP, "reply": KindReply, "drop": KindDrop, "reject": KindReject, "defer": KindDefer,
}

// refKinds maps an effect member and option name to the dependency kind
// that option names.
var refKinds = map[string]map[string]DepKind{
	"archive.s3":        {"ref": DepStorage},
	"forward.smtp":      {"ref": DepForward},
	"deliver.dedicated": {"pool": DepPool},
	"deliver.smarthost": {"ref": DepRelay, "pool": DepPool},
	"relay.smtp":        {"ref": DepRelay, "pool": DepPool},
	"reply":             {"template": DepTemplate},
	"http":              {"ref": DepEndpoint},
}

// Validate compiles and checks a draft for a listener type, resolves its
// manifest, and returns the report. Findings are diagnostics; the returned
// error is reserved for infrastructure failures.
func Validate(ctx context.Context, engine *luabox.Engine, source, listenerType string, resolver Resolver) (*Report, error) {
	sum := sha256.Sum256([]byte(source))
	report := &Report{SourceSHA256: hex.EncodeToString(sum[:]), SchemaVersion: mailfacts.SchemaV1}
	if len(source) > luabox.MaxSourceBytes {
		report.add(SeverityError, 0, 0, fmt.Sprintf("script source is %d bytes; the limit is %d", len(source), luabox.MaxSourceBytes), "split shared tables into fewer, smaller literals")
		return report, nil
	}

	bytecode, err := engine.Compile(ctx, source)
	if err != nil {
		var fault *luabox.FaultError
		if errors.As(err, &fault) {
			report.add(SeverityError, fault.Line, 0, fault.Message, "")
			return report, nil
		}
		return nil, fmt.Errorf("compile script: %w", err)
	}

	tokens, err := lexLua(source)
	if err != nil {
		report.add(SeverityError, 0, 0, err.Error(), "")
		return report, nil
	}
	report.Dependencies = parseManifest(tokens, report)
	checkEffects(tokens, listenerType, report.Dependencies, report)
	checkLoops(tokens, report)

	if _, err := engine.NewProgram(bytecode).Validate(ctx, nil); err != nil {
		var fault *luabox.FaultError
		if !errors.As(err, &fault) {
			return nil, fmt.Errorf("validate script: %w", err)
		}
		report.add(SeverityError, fault.Line, 0, fault.Message, topLevelHint(fault.Message))
	}

	if report.Valid() && resolver != nil {
		if err := resolveManifest(ctx, resolver, tokens, report); err != nil {
			return nil, err
		}
	}
	if report.Valid() {
		report.Bytecode = bytecode
	}
	return report, nil
}

func topLevelHint(message string) string {
	switch {
	case strings.Contains(message, "assignment to global"):
		return "only function handle(mail, corbie) may be global; use local for everything else"
	case strings.Contains(message, "must define function handle"):
		return "add: function handle(mail, corbie) ... end"
	}
	return ""
}

// parseManifest extracts `local deps = { kind = { "name", ... }, ... }`. The
// manifest must be a literal so the set of reachable resources is fixed by
// the published revision, before the script runs.
func parseManifest(tokens []token, report *Report) Dependencies {
	deps := Dependencies{Names: map[DepKind][]string{}}
	start := -1
	for i := 0; i+2 < len(tokens); i++ {
		if tokens[i].kind == tokName && tokens[i].text == "local" && tokens[i+1].kind == tokName && tokens[i+1].text == "deps" && tokens[i+2].text == "=" {
			if start >= 0 {
				report.add(SeverityError, tokens[i].line, tokens[i].column, "deps is declared more than once", "declare one local deps table at the top of the script")
				return deps
			}
			start = i + 3
		}
	}
	if start < 0 {
		return deps
	}
	p := &manifestParser{tokens: tokens, pos: start, report: report}
	p.parse(&deps)
	return deps
}

type manifestParser struct {
	tokens []token
	pos    int
	report *Report
}

func (p *manifestParser) peek() token {
	if p.pos >= len(p.tokens) {
		last := p.tokens[len(p.tokens)-1]
		return token{kind: tokSymbol, text: "<eof>", line: last.line, column: last.column}
	}
	return p.tokens[p.pos]
}

func (p *manifestParser) fail(at token, message string) {
	p.report.add(SeverityError, at.line, at.column, message, `deps must be a literal such as { forward = { "owner-inbox" }, sets = { "vip" } }`)
}

func (p *manifestParser) expect(symbol string) bool {
	tok := p.peek()
	if tok.kind != tokSymbol || tok.text != symbol {
		p.fail(tok, fmt.Sprintf("expected %q in deps, found %q", symbol, tok.text))
		return false
	}
	p.pos++
	return true
}

func (p *manifestParser) parse(deps *Dependencies) {
	if !p.expect("{") {
		return
	}
	for {
		tok := p.peek()
		if tok.kind == tokSymbol && tok.text == "}" {
			p.pos++
			return
		}
		if tok.kind != tokName {
			p.fail(tok, fmt.Sprintf("expected a dependency kind in deps, found %q", tok.text))
			return
		}
		kind := DepKind(tok.text)
		if !slices.Contains(DepKinds, kind) {
			p.report.add(SeverityError, tok.line, tok.column, fmt.Sprintf("deps has unknown kind %q", tok.text), "kinds are forward, relay, storage, endpoint, template, pool, and sets")
		}
		if _, seen := deps.Names[kind]; seen {
			p.report.add(SeverityError, tok.line, tok.column, fmt.Sprintf("deps.%s is declared more than once", kind), "")
		}
		p.pos++
		if !p.expect("=") || !p.expect("{") {
			return
		}
		names, ok := p.parseNames(kind)
		if !ok {
			return
		}
		deps.Names[kind] = names
		p.skipSeparator()
	}
}

// parseNames reads a kind's list of names after its opening brace, through the closing brace.
// It reports false when the list is malformed.
func (p *manifestParser) parseNames(kind DepKind) ([]string, bool) {
	names := []string{}
	for {
		item := p.peek()
		if item.kind == tokSymbol && item.text == "}" {
			p.pos++
			return names, true
		}
		if item.kind != tokString {
			p.fail(item, fmt.Sprintf("deps.%s entries must be string literals, found %q", kind, item.text))
			return nil, false
		}
		switch {
		case !depNamePattern.MatchString(item.text):
			p.report.add(SeverityError, item.line, item.column, fmt.Sprintf("deps.%s name %q is not a valid resource reference", kind, item.text), "references use letters, digits, '.', '_', and '-'")
		case slices.Contains(names, item.text):
			p.report.add(SeverityWarning, item.line, item.column, fmt.Sprintf("deps.%s lists %q twice", kind, item.text), "")
		default:
			names = append(names, item.text)
		}
		p.pos++
		p.skipSeparator()
	}
}

// skipSeparator steps over a table field separator, if one is next.
func (p *manifestParser) skipSeparator() {
	if sep := p.peek(); sep.kind == tokSymbol && (sep.text == "," || sep.text == ";") {
		p.pos++
	}
}

// checkEffects applies the token-level effect checks: unknown corbie members,
// effects on the wrong listener type, literal names missing from deps, and
// literal protected or singleton header names.
func checkEffects(tokens []token, listenerType string, deps Dependencies, report *Report) {
	for i := 0; i+2 < len(tokens); i++ {
		memberTok, effect, argStart, ok := corbieCall(tokens, i, report)
		if !ok {
			continue
		}
		if kind, isEffect := effectKinds[effect]; isEffect && !availableOn(kind, listenerType) {
			report.add(SeverityError, memberTok.line, memberTok.column, fmt.Sprintf("corbie.%s is not available on %s listeners", strings.Replace(effect, ".", ":", 1), listenerType), "")
			continue
		}
		args := callArguments(tokens, argStart)
		checkRefArguments(effect, memberTok, args, deps, report)
		if effect == "sets.contains" || effect == "sets.any" {
			checkSetsArgument(memberTok, args, deps, report)
		}
		if strings.HasPrefix(effect, "header.") {
			checkHeaderArgument(effect, args, report)
		}
		if effect == "http" {
			checkHTTPArguments(args, report)
		}
	}
}

func tokenAt(tokens []token, i int) token {
	if i < len(tokens) {
		return tokens[i]
	}
	return token{}
}

// corbieCall recognizes a use of the corbie API at tokens[i]: corbie.member, or
// corbie.member:method for a member with methods. It returns the member's token, the effect
// (member or member.method), and where the call's arguments start. An unknown member or method is
// reported, and like a value reference such as local h = corbie.header, is not a call.
func corbieCall(tokens []token, i int, report *Report) (token, string, int, bool) {
	if tokens[i].kind != tokName || tokens[i].text != "corbie" || tokenAt(tokens, i+1).text != "." || tokenAt(tokens, i+2).kind != tokName {
		return token{}, "", 0, false
	}
	if i > 0 && (tokenAt(tokens, i-1).text == "." || tokenAt(tokens, i-1).text == ":") {
		return token{}, "", 0, false
	}
	memberTok := tokenAt(tokens, i+2)
	member := memberTok.text
	methods, known := corbieMembers[member]
	if !known {
		report.add(SeverityError, memberTok.line, memberTok.column, fmt.Sprintf("corbie has no member %q", member), "see docs/concepts/routing-scripts.md for the corbie API")
		return token{}, "", 0, false
	}
	if methods == nil {
		return memberTok, member, i + 3, true
	}
	sep, methodTok := tokenAt(tokens, i+3), tokenAt(tokens, i+4)
	if sep.text != ":" && sep.text != "." {
		return token{}, "", 0, false
	}
	if methodTok.kind != tokName || !slices.Contains(methods, methodTok.text) {
		report.add(SeverityError, methodTok.line, methodTok.column, fmt.Sprintf("corbie.%s has no method %q", member, methodTok.text), "methods: "+strings.Join(methods, ", "))
		return token{}, "", 0, false
	}
	if sep.text == "." {
		report.add(SeverityError, sep.line, sep.column, fmt.Sprintf("corbie.%s.%s must be called with a colon", member, methodTok.text), fmt.Sprintf("write corbie.%s:%s(...)", member, methodTok.text))
	}
	return memberTok, member + "." + methodTok.text, i + 5, true
}

// checkRefArguments checks that an effect's resource options name dependencies the script
// declares. A pool is optional except for a dedicated delivery.
func checkRefArguments(effect string, memberTok token, args []token, deps Dependencies, report *Report) {
	for option, depKind := range refKinds[effect] {
		optional := option == "pool" && effect != "deliver.dedicated"
		if optional && !hasOption(args, option) {
			continue
		}
		if _, declared := deps.Names[depKind]; !declared {
			report.add(SeverityError, memberTok.line, memberTok.column,
				fmt.Sprintf("corbie.%s needs deps.%s, which the script does not declare", strings.Replace(effect, ".", ":", 1), depKind),
				fmt.Sprintf(`add %s = { "<name>" } to local deps`, depKind))
			continue
		}
		for j := 0; j+2 < len(args); j++ {
			if args[j].kind != tokName || args[j].text != option || args[j+1].text != "=" || args[j+2].kind != tokString {
				continue
			}
			if name := args[j+2]; !deps.Declares(depKind, name.text) {
				report.add(SeverityError, name.line, name.column, fmt.Sprintf("%s %q is not declared under deps.%s", depKind, name.text, depKind), "")
			}
		}
	}
}

func checkSetsArgument(memberTok token, args []token, deps Dependencies, report *Report) {
	if _, declared := deps.Names[DepSets]; !declared {
		report.add(SeverityError, memberTok.line, memberTok.column, "corbie.sets needs deps.sets, which the script does not declare", `add sets = { "<name>" } to local deps`)
	} else if len(args) > 0 && args[0].kind == tokString && !deps.Declares(DepSets, args[0].text) {
		report.add(SeverityError, args[0].line, args[0].column, fmt.Sprintf("recipient set %q is not declared under deps.sets", args[0].text), "")
	}
}

// checkHeaderArgument checks a literal header name a header effect names.
func checkHeaderArgument(effect string, args []token, report *Report) {
	if len(args) == 0 || args[0].kind != tokString {
		return
	}
	name := args[0]
	lower := strings.ToLower(strings.TrimSpace(name.text))
	if actionvalidation.IsProtectedModifyHeader(lower) {
		report.add(SeverityError, name.line, name.column, fmt.Sprintf("header %q is protected and cannot be modified", textproto.CanonicalMIMEHeaderKey(name.text)), "")
	} else if _, singleton := singletonHeaders[lower]; singleton && effect == "header.append" {
		report.add(SeverityError, name.line, name.column, fmt.Sprintf("header %q may appear only once", textproto.CanonicalMIMEHeaderKey(name.text)), "use corbie.header:set instead of append")
	}
}

// hasOption reports whether a call's argument tokens set option = ....
func hasOption(args []token, option string) bool {
	for j := 0; j+1 < len(args); j++ {
		if args[j].kind == tokName && args[j].text == option && args[j+1].text == "=" {
			return true
		}
	}
	return false
}

// callArguments returns the tokens of a call's argument list starting at
// pos, which is the opening ( or { (or a string literal call).
func callArguments(tokens []token, pos int) []token {
	if pos >= len(tokens) {
		return nil
	}
	open := tokens[pos].text
	if tokens[pos].kind == tokString {
		return tokens[pos : pos+1]
	}
	closing := map[string]string{"(": ")", "{": "}"}[open]
	if closing == "" {
		return nil
	}
	depth := 0
	for j := pos; j < len(tokens); j++ {
		if tokens[j].kind != tokSymbol {
			continue
		}
		switch tokens[j].text {
		case "(", "{", "[":
			depth++
		case ")", "}", "]":
			depth--
			if depth == 0 {
				return tokens[pos+1 : j]
			}
		}
	}
	return tokens[pos+1:]
}

// checkLoops warns about `while true do` and `repeat ... until false` loops
// whose bodies contain no break or return.
func checkLoops(tokens []token, report *Report) {
	for i := 0; i+2 < len(tokens); i++ {
		if tokens[i].kind == tokName && tokens[i].text == "while" && tokens[i+1].text == "true" && tokens[i+2].text == "do" {
			if !bodyExits(tokens, i+3, "end") {
				report.add(SeverityWarning, tokens[i].line, tokens[i].column, "probable unbounded loop: while true with no break or return", "bound the loop; the invocation deadline faults a script that never returns")
			}
		}
		if tokens[i].kind == tokName && tokens[i].text == "repeat" {
			if end := blockEnd(tokens, i+1, "until"); end >= 0 && end+1 < len(tokens) && tokens[end+1].text == "false" && !bodyExits(tokens, i+1, "until") {
				report.add(SeverityWarning, tokens[i].line, tokens[i].column, "probable unbounded loop: repeat ... until false with no break or return", "bound the loop; the invocation deadline faults a script that never returns")
			}
		}
	}
}

func blockEnd(tokens []token, pos int, closer string) int {
	depth := 0
	for j := pos; j < len(tokens); j++ {
		if tokens[j].kind != tokName {
			continue
		}
		switch tokens[j].text {
		case "if", "function", "do", "repeat":
			depth++
		case "end", "until":
			if depth == 0 && tokens[j].text == closer {
				return j
			}
			depth--
		}
	}
	return -1
}

func bodyExits(tokens []token, pos int, closer string) bool {
	end := blockEnd(tokens, pos, closer)
	if end < 0 {
		end = len(tokens)
	}
	for j := pos; j < end; j++ {
		if tokens[j].kind == tokName && (tokens[j].text == "break" || tokens[j].text == "return") {
			return true
		}
	}
	return false
}

// resolveManifest resolves every declared name through the resolver and
// records resolved pool leases.
func resolveManifest(ctx context.Context, resolver Resolver, tokens []token, report *Report) error {
	positions := firstStringPositions(tokens)
	for _, kind := range DepKinds {
		for _, name := range report.Dependencies.Names[kind] {
			id, err := resolver.Resolve(ctx, kind, name)
			if err != nil {
				if !errors.Is(err, ErrResourceInvalid) {
					return fmt.Errorf("resolve deps.%s %q: %w", kind, name, err)
				}
				pos := positions[name]
				report.add(SeverityError, pos.line, pos.column, err.Error(), "")
				continue
			}
			if kind == DepPool {
				setPoolID(&report.Dependencies, name, id)
			}
		}
	}
	return nil
}

func setPoolID(deps *Dependencies, name, id string) {
	if deps.PoolIDs == nil {
		deps.PoolIDs = map[string]string{}
	}
	deps.PoolIDs[name] = id
}

// firstStringPositions maps each string literal to its first token, where a report about the
// name points.
func firstStringPositions(tokens []token) map[string]token {
	positions := make(map[string]token)
	for _, tok := range tokens {
		if tok.kind != tokString {
			continue
		}
		if _, seen := positions[tok.text]; !seen {
			positions[tok.text] = tok
		}
	}
	return positions
}
