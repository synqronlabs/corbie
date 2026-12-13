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
	l := &lexer{source: source, line: 1, column: 1}
	for l.i < len(source) {
		if err := l.next(); err != nil {
			return nil, err
		}
	}
	return l.tokens, nil
}

// lexer is lexLua's position in the source and the tokens read so far.
type lexer struct {
	source       string
	i            int
	line, column int
	tokens       []token
}

func (l *lexer) advance(n int) {
	for range n {
		if l.i >= len(l.source) {
			return
		}
		if l.source[l.i] == '\n' {
			l.line++
			l.column = 1
		} else {
			l.column++
		}
		l.i++
	}
}

func (l *lexer) emit(kind tokenKind, text string, line, column int) {
	l.tokens = append(l.tokens, token{kind: kind, text: text, line: line, column: column})
}

// next reads whatever starts at the current position: space, a comment, or one token.
func (l *lexer) next() error {
	source, i := l.source, l.i
	c := source[i]
	switch {
	case isSpace(c):
		l.advance(1)
		return nil
	case strings.HasPrefix(source[i:], "--"):
		return l.comment()
	case isNameStart(c):
		l.name()
		return nil
	case isDigit(c) || (c == '.' && i+1 < len(source) && isDigit(source[i+1])):
		l.number()
		return nil
	case c == '"' || c == '\'':
		return l.quoted(c)
	case c == '[':
		return l.bracket()
	default:
		l.symbol()
		return nil
	}
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == '\v'
}

func (l *lexer) comment() error {
	l.advance(2)
	if level, ok := longBracketLevel(l.source[l.i:]); ok {
		end, found := findLongBracketEnd(l.source[l.i:], level)
		if !found {
			return fmt.Errorf("line %d: unterminated long comment", l.line)
		}
		l.advance(end)
		return nil
	}
	for l.i < len(l.source) && l.source[l.i] != '\n' {
		l.advance(1)
	}
	return nil
}

func (l *lexer) name() {
	start, line, column := l.i, l.line, l.column
	for l.i < len(l.source) && isNamePart(l.source[l.i]) {
		l.advance(1)
	}
	l.emit(tokName, l.source[start:l.i], line, column)
}

func (l *lexer) number() {
	start, line, column := l.i, l.line, l.column
	for l.i < len(l.source) && (isNamePart(l.source[l.i]) || l.source[l.i] == '.' || l.exponentSign(start)) {
		l.advance(1)
	}
	l.emit(tokNumber, l.source[start:l.i], line, column)
}

// exponentSign reports whether the current byte is the sign of an exponent in the number that
// began at start.
func (l *lexer) exponentSign(start int) bool {
	c := l.source[l.i]
	return (c == '+' || c == '-') && l.i > start && strings.ContainsRune("eEpP", rune(l.source[l.i-1]))
}

// quoted reads a string closed by quote on the same line, taking each escaped byte literally.
func (l *lexer) quoted(quote byte) error {
	line, column := l.line, l.column
	l.advance(1)
	var b strings.Builder
	for l.i < len(l.source) {
		ch := l.source[l.i]
		switch {
		case ch == quote:
			l.advance(1)
			l.emit(tokString, b.String(), line, column)
			return nil
		case ch == '\n':
			return fmt.Errorf("line %d: unterminated string", line)
		case ch == '\\' && l.i+1 < len(l.source):
			b.WriteByte(l.source[l.i+1])
			l.advance(2)
		default:
			b.WriteByte(ch)
			l.advance(1)
		}
	}
	return fmt.Errorf("line %d: unterminated string", line)
}

// bracket reads a long string, or a lone [ symbol.
func (l *lexer) bracket() error {
	level, ok := longBracketLevel(l.source[l.i:])
	if !ok {
		l.emit(tokSymbol, "[", l.line, l.column)
		l.advance(1)
		return nil
	}
	line, column := l.line, l.column
	end, found := findLongBracketEnd(l.source[l.i:], level)
	if !found {
		return fmt.Errorf("line %d: unterminated long string", line)
	}
	body := l.source[l.i+level+2 : l.i+end-level-2]
	body = strings.TrimPrefix(body, "\n")
	l.advance(end)
	l.emit(tokString, body, line, column)
	return nil
}

func (l *lexer) symbol() {
	symbol := string(l.source[l.i])
	for _, candidate := range []string{"...", "..", "==", "~=", "<=", ">=", "//", "::", "<<", ">>"} {
		if strings.HasPrefix(l.source[l.i:], candidate) {
			symbol = candidate
			break
		}
	}
	l.emit(tokSymbol, symbol, l.line, l.column)
	l.advance(len(symbol))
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
