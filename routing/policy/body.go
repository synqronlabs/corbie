// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

// UsesBody reports whether source accesses the mail.body fact or one of its
// methods outside comments and string literals. The control plane uses it to
// require body access for a script before publishing or simulating it, and to
// refuse turning body access off while the live script uses it.
//
// This is a conservative token-level analysis, not a full Lua dataflow pass:
// it follows the declared name of handle's first parameter, simple local or
// assignment aliases of the mail object, parenthesized expressions, and dot
// or bracket body access. It does not follow aliases passed through function
// calls, tables, returns, or control flow.
func UsesBody(source string) (bool, error) {
	tokens, err := lexLua(source)
	if err != nil {
		return false, err
	}
	return usesBodyTokens(tokens), nil
}

func usesBodyTokens(tokens []token) bool {
	mailNames := initialMailNames(tokens)
	for i := range tokens {
		if end, ok := parseMailExpr(tokens, i, mailNames); ok && isBodyField(tokens, end) {
			return true
		}
		if name, exprStart, ok := mailAliasAssignment(tokens, i); ok {
			if end, isMail := parseMailExpr(tokens, exprStart, mailNames); isMail && expressionEnds(tokens, end) {
				mailNames[name] = true
			}
		}
	}
	return false
}

// initialMailNames returns the names that refer to the mail object at the
// start of the script: handle's first parameter and the conventional "mail"
// name, kept so snippets and older sources are still recognized.
func initialMailNames(tokens []token) map[string]bool {
	names := map[string]bool{"mail": true}
	for i := 0; i+3 < len(tokens); i++ {
		if tokens[i].kind != tokName || tokens[i].text != "function" ||
			tokens[i+1].kind != tokName || tokens[i+1].text != "handle" ||
			tokens[i+2].kind != tokSymbol || tokens[i+2].text != "(" {
			continue
		}
		if tokens[i+3].kind == tokName {
			names[tokens[i+3].text] = true
		}
		break
	}
	return names
}

// parseMailExpr matches a mail-object name or a parenthesized mail expression
// starting at start, returning the index just past it.
func parseMailExpr(tokens []token, start int, mailNames map[string]bool) (int, bool) {
	if start >= len(tokens) {
		return 0, false
	}
	tok := tokens[start]
	if tok.kind == tokName {
		if !mailNames[tok.text] {
			return 0, false
		}
		if start > 0 && (tokens[start-1].text == "." || tokens[start-1].text == ":") {
			return 0, false
		}
		return start + 1, true
	}
	if tok.kind != tokSymbol || tok.text != "(" {
		return 0, false
	}
	end, ok := parseMailExpr(tokens, start+1, mailNames)
	if !ok || end >= len(tokens) || tokens[end].kind != tokSymbol || tokens[end].text != ")" {
		return 0, false
	}
	return end + 1, true
}

// mailAliasAssignment recognizes `local name = ...` and `name = ...` at i.
func mailAliasAssignment(tokens []token, i int) (string, int, bool) {
	if tokens[i].kind != tokName {
		return "", 0, false
	}
	if tokens[i].text == "local" {
		return localMailAlias(tokens, i)
	}
	return assignedMailAlias(tokens, i)
}

func localMailAlias(tokens []token, i int) (string, int, bool) {
	if i+2 >= len(tokens) || tokens[i+1].kind != tokName ||
		tokens[i+2].kind != tokSymbol || tokens[i+2].text != "=" {
		return "", 0, false
	}
	return tokens[i+1].text, i + 3, true
}

func assignedMailAlias(tokens []token, i int) (string, int, bool) {
	if i+1 >= len(tokens) || tokens[i+1].kind != tokSymbol || tokens[i+1].text != "=" ||
		isLuaKeyword(tokens[i].text) {
		return "", 0, false
	}
	if i > 0 && aliasCannotFollow(tokens[i-1]) {
		return "", 0, false
	}
	return tokens[i].text, i + 2, true
}

func aliasCannotFollow(prev token) bool {
	return prev.kind == tokSymbol && (prev.text == "." || prev.text == ":" || prev.text == "{" || prev.text == ",")
}

// expressionEnds reports whether the mail expression ending at end is the
// whole right-hand side, rather than the start of a field, index, or operator.
func expressionEnds(tokens []token, end int) bool {
	if end >= len(tokens) {
		return true
	}
	tok := tokens[end]
	if tok.kind == tokString {
		return false
	}
	if tok.kind == tokSymbol {
		switch tok.text {
		case ".", "[", ":", "(", "{", "..", "+", "-", "*", "/", "//", "%", "^",
			"==", "~=", "<", "<=", ">", ">=", "&", "|", "~", "<<", ">>":
			return false
		}
	}
	return true
}

func isLuaKeyword(name string) bool {
	switch name {
	case "and", "break", "do", "else", "elseif", "end", "false", "for", "function",
		"goto", "if", "in", "local", "nil", "not", "or", "repeat", "return",
		"then", "true", "until", "while":
		return true
	}
	return false
}

func isBodyField(tokens []token, start int) bool {
	if start+1 < len(tokens) && tokens[start].kind == tokSymbol && tokens[start].text == "." &&
		tokens[start+1].kind == tokName && tokens[start+1].text == "body" {
		return true
	}
	return start+2 < len(tokens) && tokens[start].kind == tokSymbol && tokens[start].text == "[" &&
		tokens[start+1].kind == tokString && tokens[start+1].text == "body" &&
		tokens[start+2].kind == tokSymbol && tokens[start+2].text == "]"
}
