// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

import (
	"fmt"
	"strings"
)

// tokenKind classifies a Lua token for the save-time checks. The lexer is not
// a parser: the guest's compiler is the authority on syntax, and these checks
// only need names, strings, and punctuation with positions.
type tokenKind int

const (
	tokName tokenKind = iota
	tokString
	tokNumber
	tokSymbol
)

type token struct {
	kind   tokenKind
	text   string // the name, the decoded string literal, or the symbol
	line   int
	column int
}

// lexLua tokenizes Lua 5.4 source, skipping comments. It returns an error for
// an unterminated string or long bracket; the compiler reports other syntax.
func lexLua(source string) ([]token, error) {
	var tokens []token
	line, column := 1, 1
	i := 0
	advance := func(n int) {
		for range n {
			if i >= len(source) {
				return
			}
			if source[i] == '\n' {
				line++
				column = 1
			} else {
				column++
			}
			i++
		}
	}
	for i < len(source) {
		c := source[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == '\v':
			advance(1)
		case strings.HasPrefix(source[i:], "--"):
			advance(2)
			if level, ok := longBracketLevel(source[i:]); ok {
				end, found := findLongBracketEnd(source[i:], level)
				if !found {
					return nil, fmt.Errorf("line %d: unterminated long comment", line)
				}
				advance(end)
				continue
			}
			for i < len(source) && source[i] != '\n' {
				advance(1)
			}
		case isNameStart(c):
			start, startLine, startColumn := i, line, column
			for i < len(source) && isNamePart(source[i]) {
				advance(1)
			}
			tokens = append(tokens, token{kind: tokName, text: source[start:i], line: startLine, column: startColumn})
		case isDigit(c) || (c == '.' && i+1 < len(source) && isDigit(source[i+1])):
			start, startLine, startColumn := i, line, column
			for i < len(source) && (isNamePart(source[i]) || source[i] == '.' ||
				((source[i] == '+' || source[i] == '-') && i > start && strings.ContainsRune("eEpP", rune(source[i-1])))) {
				advance(1)
			}
			tokens = append(tokens, token{kind: tokNumber, text: source[start:i], line: startLine, column: startColumn})
		case c == '"' || c == '\'':
			startLine, startColumn := line, column
			advance(1)
			var b strings.Builder
			closed := false
			for i < len(source) {
				ch := source[i]
				if ch == c {
					advance(1)
					closed = true
					break
				}
				if ch == '\n' {
					break
				}
				if ch == '\\' && i+1 < len(source) {
					b.WriteByte(source[i+1])
					advance(2)
					continue
				}
				b.WriteByte(ch)
				advance(1)
			}
			if !closed {
				return nil, fmt.Errorf("line %d: unterminated string", startLine)
			}
			tokens = append(tokens, token{kind: tokString, text: b.String(), line: startLine, column: startColumn})
		case c == '[':
			if level, ok := longBracketLevel(source[i:]); ok {
				startLine, startColumn := line, column
				end, found := findLongBracketEnd(source[i:], level)
				if !found {
					return nil, fmt.Errorf("line %d: unterminated long string", startLine)
				}
				body := source[i+level+2 : i+end-level-2]
				body = strings.TrimPrefix(body, "\n")
				advance(end)
				tokens = append(tokens, token{kind: tokString, text: body, line: startLine, column: startColumn})
				continue
			}
			tokens = append(tokens, token{kind: tokSymbol, text: "[", line: line, column: column})
			advance(1)
		default:
			symbol := string(c)
			for _, candidate := range []string{"...", "..", "==", "~=", "<=", ">=", "//", "::", "<<", ">>"} {
				if strings.HasPrefix(source[i:], candidate) {
					symbol = candidate
					break
				}
			}
			tokens = append(tokens, token{kind: tokSymbol, text: symbol, line: line, column: column})
			advance(len(symbol))
		}
	}
	return tokens, nil
}

// longBracketLevel reports whether s starts with [[ or [=*[ and its level.
func longBracketLevel(s string) (int, bool) {
	if !strings.HasPrefix(s, "[") {
		return 0, false
	}
	level := 0
	for level+1 < len(s) && s[level+1] == '=' {
		level++
	}
	if level+1 < len(s) && s[level+1] == '[' {
		return level, true
	}
	return 0, false
}

// findLongBracketEnd returns the offset just past the matching ]=*].
func findLongBracketEnd(s string, level int) (int, bool) {
	closing := "]" + strings.Repeat("=", level) + "]"
	idx := strings.Index(s[level+2:], closing)
	if idx < 0 {
		return 0, false
	}
	return level + 2 + idx + len(closing), true
}

func isNameStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isNamePart(c byte) bool { return isNameStart(c) || isDigit(c) }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
