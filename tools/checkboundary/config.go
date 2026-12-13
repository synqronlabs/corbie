// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	termsFile = ".boundary-terms"
	allowFile = ".boundary-allow"

	// anyTerm in an allow entry permits every term under its glob.
	anyTerm = "*"
)

// A term is a commercial word or phrase, lower case, split into words.
type term struct {
	name  string
	words []string
}

// matchesAt reports whether the term's words prefix the words starting at ws[i].
func (t term) matchesAt(ws []word, i int) bool {
	if i+len(t.words) > len(ws) {
		return false
	}
	for j, w := range t.words {
		if !strings.HasPrefix(ws[i+j].text, w) {
			return false
		}
	}
	return true
}

func loadTerms(root string) ([]term, error) {
	lines, err := readEntries(filepath.Join(root, termsFile))
	if err != nil {
		return nil, err
	}
	terms := make([]term, 0, len(lines))
	for _, l := range lines {
		name := strings.ToLower(l.text)
		terms = append(terms, term{name: name, words: strings.Fields(name)})
	}
	if len(terms) == 0 {
		return nil, fmt.Errorf("%s lists no terms", termsFile)
	}
	return terms, nil
}

// An allowEntry permits one term, or every term, in the files its glob matches.
type allowEntry struct {
	line int
	glob string
	term string
	used bool
}

type allowList struct {
	entries []*allowEntry
}

// loadAllow reads entries of the form "glob | term | reason". The reason is required: an exception
// nobody can explain is not reviewed.
func loadAllow(root string) (*allowList, error) {
	lines, err := readEntries(filepath.Join(root, allowFile))
	if errors.Is(err, os.ErrNotExist) {
		return &allowList{}, nil
	}
	if err != nil {
		return nil, err
	}
	list := &allowList{}
	for _, l := range lines {
		fields := strings.Split(l.text, "|")
		if len(fields) != 3 || strings.TrimSpace(fields[2]) == "" {
			return nil, fmt.Errorf("%s:%d: want \"glob | term | reason\"", allowFile, l.line)
		}
		e := &allowEntry{
			line: l.line,
			glob: strings.TrimSpace(fields[0]),
			term: strings.ToLower(strings.TrimSpace(fields[1])),
		}
		if _, err := globMatch(e.glob, ""); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", allowFile, l.line, err)
		}
		list.entries = append(list.entries, e)
	}
	return list, nil
}

// permits reports whether an entry covers f, and marks every covering entry as used.
func (a *allowList) permits(f finding) bool {
	ok := false
	for _, e := range a.entries {
		if e.term != anyTerm && e.term != f.term {
			continue
		}
		if m, _ := globMatch(e.glob, f.path); m {
			e.used = true
			ok = true
		}
	}
	return ok
}

func (a *allowList) unused() []*allowEntry {
	var out []*allowEntry
	for _, e := range a.entries {
		if !e.used {
			out = append(out, e)
		}
	}
	return out
}

type entry struct {
	line int
	text string
}

// readEntries returns the non-blank lines of a file with "#" comments removed.
func readEntries(p string) ([]entry, error) {
	b, err := os.ReadFile(p) // #nosec G304 -- a fixed file name under the root the operator passed.
	if err != nil {
		return nil, err
	}
	var entries []entry
	for i, line := range strings.Split(string(b), "\n") {
		text, _, _ := strings.Cut(line, "#")
		if text = strings.TrimSpace(text); text != "" {
			entries = append(entries, entry{line: i + 1, text: text})
		}
	}
	return entries, nil
}
