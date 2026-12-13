// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const source = `package p

type T struct{}

func Long() {
	_ = 1
}

func (t *T) Method() {
	_ = 2
}
`

type fixtureIssue struct {
	linter, text string
	line         int
}

// setup writes the source and a baseline into a temporary module root, changes into it as
// golangci-lint would run, and returns a JSON report holding the given issues.
func setup(t *testing.T, baseline string, issues []fixtureIssue) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "p.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".limits-baseline"), []byte(baseline), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)

	report := struct {
		Issues []issue `json:"Issues"`
	}{}
	for _, fi := range issues {
		var is issue
		is.FromLinter, is.Text, is.Pos.Filename, is.Pos.Line = fi.linter, fi.text, "p.go", fi.line
		report.Issues = append(report.Issues, is)
	}
	b, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n2 issues:\n"
}

func check(t *testing.T, report string) (int, string) {
	t.Helper()
	problems, err := run(strings.NewReader(report), ".limits-baseline", ".")
	if err != nil {
		t.Fatal(err)
	}
	return len(problems), strings.Join(problems, "\n")
}

func TestBaselinedFindingsPass(t *testing.T) {
	report := setup(t, "# copied\np.go | Long | funlen\np.go | T.Method | revive:argument-limit\n",
		[]fixtureIssue{
			{"funlen", "Function 'Long' is too long", 5},
			{"revive", "argument-limit: maximum number of arguments", 9},
		})
	if n, out := check(t, report); n != 0 {
		t.Fatalf("want no problems, got %d:\n%s", n, out)
	}
}

func TestNewFindingFails(t *testing.T) {
	report := setup(t, "p.go | Long | funlen\n", []fixtureIssue{
		{"funlen", "Function 'Long' is too long", 5},
		{"gocyclo", "cyclomatic complexity 16", 6}, // inside Long, but a different linter
	})
	n, out := check(t, report)
	if n != 1 || !strings.Contains(out, "p.go | Long | gocyclo") {
		t.Fatalf("want the gocyclo finding reported, got %d:\n%s", n, out)
	}
}

func TestStaleEntryFails(t *testing.T) {
	report := setup(t, "p.go | Long | funlen\np.go | T.Method | nestif\n", []fixtureIssue{
		{"funlen", "Function 'Long' is too long", 5},
	})
	n, out := check(t, report)
	if n != 1 || !strings.Contains(out, ".limits-baseline:2:") {
		t.Fatalf("want the stale entry on line 2 reported, got %d:\n%s", n, out)
	}
}

func TestMalformedBaselineIsAnError(t *testing.T) {
	report := setup(t, "p.go Long funlen\n", nil)
	if _, err := run(strings.NewReader(report), ".limits-baseline", "."); err == nil {
		t.Fatal("want an error for a malformed entry")
	}
}
