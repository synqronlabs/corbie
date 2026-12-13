// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
)

// scannedExtensions are the file types the boundary covers. A file under a testdata directory is
// scanned whatever its extension, because fixtures are where tangles hide. Mail templates are
// .html and .txt files: what a customer reads is covered too.
var scannedExtensions = map[string]bool{
	".go": true, ".sql": true, ".proto": true,
	".yaml": true, ".yml": true,
	".tmpl": true, ".gotmpl": true, ".tpl": true,
	".html": true, ".txt": true,
}

// exempt are root-relative paths that must be able to describe the boundary.
var exempt = map[string]bool{
	"docs":            true,
	"ARCHITECTURE.md": true,
}

// skippedDirs are never source: version control and tool caches.
var skippedDirs = map[string]bool{
	".git": true, ".cache": true, "node_modules": true,
}

// downloadedDir reports whether rel is a directory a tool fills from outside the repository: the
// Helm charts kustomize downloads into a deploy kustomization's charts/ (make check-deploy), which
// are gitignored and are third-party code, not core's.
func downloadedDir(rel string, d fs.DirEntry) bool {
	return d.IsDir() && d.Name() == "charts" && strings.HasPrefix(rel, "deploy/")
}

// localStateDir is where make dev-up writes the local stack's generated keys and rendered
// manifests. It is gitignored, and the third-party CRDs rendered into it are not core's code.
const localStateDir = "deploy/local/.state"

// A finding is one occurrence of a term on one line of one file.
type finding struct {
	path string // slash-separated, relative to the core root
	line int
	term string
	text string // the identifier or word that matched
}

func scanTree(root string, terms []term) ([]finding, error) {
	var findings []finding
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if exempt[rel] || (d.IsDir() && skippedDirs[d.Name()]) || downloadedDir(rel, d) ||
			rel == localStateDir {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || !scanned(rel) {
			return nil
		}
		found, err := scanFile(p, rel, terms)
		findings = append(findings, found...)
		return err
	})
	return findings, err
}

func scanned(rel string) bool {
	if path.Base(rel) == "go.mod" {
		return true
	}
	if strings.HasPrefix(rel, "testdata/") || strings.Contains(rel, "/testdata/") {
		return true
	}
	return scannedExtensions[path.Ext(rel)]
}

func scanFile(p, rel string, terms []term) ([]finding, error) {
	b, err := os.ReadFile(p) // #nosec G304 -- walking the repository tree is this tool's job.
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", rel, err)
	}
	var findings []finding
	for i, line := range strings.Split(string(b), "\n") {
		for _, m := range matchLine(line, terms) {
			findings = append(findings, finding{path: rel, line: i + 1, term: m.term, text: m.text})
		}
	}
	return findings, nil
}

type match struct {
	term string
	text string
}

// matchLine reports each term that appears in line. A term of several words matches consecutive
// words within one identifier or across adjacent identifiers.
func matchLine(line string, terms []term) []match {
	var words []word
	for _, ident := range identifiers(line) {
		for _, w := range splitIdentifier(ident) {
			words = append(words, word{text: strings.ToLower(w), ident: ident})
		}
	}

	var matches []match
	for _, t := range terms {
		for i := range words {
			if t.matchesAt(words, i) {
				matches = append(matches, match{term: t.name, text: words[i].ident})
			}
		}
	}
	return matches
}

type word struct {
	text  string // lower case
	ident string // the identifier it came from, for the report
}

// identifiers splits a line into runs of letters and digits joined by underscores. Every other
// rune separates identifiers.
func identifiers(line string) []string {
	return strings.FieldsFunc(line, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	})
}

// splitIdentifier splits an identifier into words at underscores, letter-digit changes, and case
// changes: "HTTPServer_v2" becomes "HTTP", "Server", "v", "2".
func splitIdentifier(ident string) []string {
	var words []string
	for _, part := range strings.Split(ident, "_") {
		words = append(words, splitCase([]rune(part))...)
	}
	return words
}

func splitCase(rs []rune) []string {
	var words []string
	start := 0
	for i := 1; i < len(rs); i++ {
		if boundary(rs, i) {
			words = append(words, string(rs[start:i]))
			start = i
		}
	}
	if start < len(rs) {
		words = append(words, string(rs[start:]))
	}
	return words
}

// boundary reports whether a new word starts at rs[i].
func boundary(rs []rune, i int) bool {
	prev, cur := rs[i-1], rs[i]
	switch {
	case unicode.IsDigit(prev) != unicode.IsDigit(cur):
		return true
	case unicode.IsLower(prev) && unicode.IsUpper(cur):
		return true
	case unicode.IsUpper(prev) && unicode.IsUpper(cur):
		// The last capital of an acronym starts the next word: "HTTPServer".
		return i+1 < len(rs) && unicode.IsLower(rs[i+1])
	default:
		return false
	}
}
