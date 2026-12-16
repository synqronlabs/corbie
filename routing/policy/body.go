// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

// UsesBody reports whether source accesses the mail.body fact or one of its
// methods outside comments and string literals. The control plane uses it to
// require body access for a script before publishing or simulating it, and to
// refuse turning body access off while the live script uses it.
func UsesBody(source string) (bool, error) {
	tokens, err := lexLua(source)
	if err != nil {
		return false, err
	}
	return usesBodyTokens(tokens), nil
}

func usesBodyTokens(tokens []token) bool {
	for i := range tokens {
		if isMailName(tokens, i) && isBodyField(tokens, i+1) {
			return true
		}
	}
	return false
}

func isMailName(tokens []token, i int) bool {
	if tokens[i].kind != tokName || tokens[i].text != "mail" {
		return false
	}
	return i == 0 || (tokens[i-1].text != "." && tokens[i-1].text != ":")
}

func isBodyField(tokens []token, start int) bool {
	if start+2 < len(tokens) && tokens[start].kind == tokSymbol && tokens[start].text == "." &&
		tokens[start+1].kind == tokName && tokens[start+1].text == "body" {
		return true
	}
	return start+3 < len(tokens) && tokens[start].kind == tokSymbol && tokens[start].text == "[" &&
		tokens[start+1].kind == tokString && tokens[start+1].text == "body" &&
		tokens[start+2].kind == tokSymbol && tokens[start+2].text == "]"
}
