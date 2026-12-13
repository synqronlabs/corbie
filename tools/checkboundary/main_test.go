// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const testTerms = "# terms\nbilling\nsubscription\ninvoice\ncustomer account\n"

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func runTree(t *testing.T, files map[string]string) (int, string) {
	t.Helper()
	problems, err := run(writeTree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	return len(problems), strings.Join(problems, "\n")
}

func TestRunFindsTermsInNamesAndComments(t *testing.T) {
	cases := map[string]struct {
		file string
		body string
		want int
	}{
		"sql comment":          {"store/x.sql", "-- billing\n", 1},
		"snake case column":    {"store/x.sql", "ALTER TABLE t ADD billing_status text;\n", 1},
		"camel case name":      {"ledger/x.go", "var BillingMetric int\n", 1},
		"plural":               {"bus/x.go", "// two subscriptions\n", 1},
		"phrase across idents": {"x.yaml", "owner: customer_account\n", 1},
		"phrase in camel case": {"x.go", "type CustomerAccount struct{}\n", 1},
		"import path":          {"go.mod", "require github.com/example/invoice-sdk v1.0.0\n", 1},
		"fixture any ext":      {"mail/testdata/a.eml", "Subject: your invoice\n", 1},
		"html template":        {"systemmail/templates/k/body.html", "<p>Your invoice</p>\n", 1},
		"text template":        {"systemmail/templates/k/body.txt", "Your invoice is ready.\n", 1},
		"not a prefix":         {"x.go", "var rebilling int\n", 0},
		"unscanned extension":  {"notes.md", "billing\n", 0},
		"docs exempt":          {"docs/x.yaml", "billing: true\n", 0},
		"architecture exempt":  {"ARCHITECTURE.md", "billing\n", 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			n, out := runTree(t, map[string]string{termsFile: testTerms, tc.file: tc.body})
			if n != tc.want {
				t.Fatalf("problems = %d, want %d; output:\n%s", n, tc.want, out)
			}
		})
	}
}

func TestRunAllowList(t *testing.T) {
	files := map[string]string{
		termsFile:          testTerms,
		"bus/consume.go":   "sub *nats.Subscription\n",
		"bus/x/deeper.go":  "// a subscription\n",
		"service/mta/a.go": "// a subscription\n",
		allowFile:          "bus/** | subscription | NATS subscriptions\n",
	}
	n, out := runTree(t, files)
	if n != 1 || !strings.Contains(out, "service/mta/a.go:1:") {
		t.Fatalf("want only service/mta/a.go reported; got %d:\n%s", n, out)
	}
}

func TestRunReportsUnusedAllowEntry(t *testing.T) {
	n, out := runTree(t, map[string]string{
		termsFile: testTerms,
		allowFile: "\n# comment\nbus/** | invoice | stale reason\n",
	})
	if n != 1 || !strings.Contains(out, ".boundary-allow:3:") {
		t.Fatalf("want the stale entry on line 3 reported; got %d:\n%s", n, out)
	}
}

func TestRunSkipsDownloadedCharts(t *testing.T) {
	n, out := runTree(t, map[string]string{
		termsFile:                               testTerms,
		"deploy/base/charts/operator/crds.yaml": "billing: true\n",
		"deploy/base/kustomization.yaml":        "resources: []\n",
		"service/charts/report.go":              "package charts // billing\n",
	})
	if n != 1 || !strings.Contains(out, "service/charts/report.go") {
		t.Fatalf("want only the charts directory outside deploy/ scanned; got %d:\n%s", n, out)
	}
}

func TestRunSkipsLocalStackState(t *testing.T) {
	n, out := runTree(t, map[string]string{
		termsFile:                         testTerms,
		"deploy/local/.state/local.yaml":  "billing: true\n",
		"deploy/local/kustomization.yaml": "resources: []\n",
		"deploy/other/.state/config.yaml": "billing: true\n",
	})
	if n != 1 || !strings.Contains(out, "deploy/other/.state/config.yaml") {
		t.Fatalf("want only the local stack's generated state skipped; got %d:\n%s", n, out)
	}
}

func TestRunRejectsAllowEntryWithoutReason(t *testing.T) {
	root := writeTree(t, map[string]string{termsFile: testTerms, allowFile: "bus/** | billing |\n"})
	if _, err := run(root); err == nil {
		t.Fatal("want an error for an entry without a reason")
	}
}

func TestSplitIdentifier(t *testing.T) {
	cases := map[string][]string{
		"HTTPServer_v2":  {"HTTP", "Server", "v", "2"},
		"billingStatus":  {"billing", "Status"},
		"BillableMetric": {"Billable", "Metric"},
		"ID":             {"ID"},
		"snake_case":     {"snake", "case"},
	}
	for in, want := range cases {
		if got := splitIdentifier(in); !reflect.DeepEqual(got, want) {
			t.Errorf("splitIdentifier(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGlobMatch(t *testing.T) {
	cases := []struct {
		glob, name string
		want       bool
	}{
		{"bus/**", "bus/a.go", true},
		{"bus/**", "bus/x/y/a.go", true},
		{"bus/**", "busy/a.go", false},
		{"**/testdata/*.eml", "mail/dsn/testdata/a.eml", true},
		{"service/*/a.go", "service/mta/a.go", true},
		{"service/*/a.go", "service/mta/x/a.go", false},
	}
	for _, tc := range cases {
		got, err := globMatch(tc.glob, tc.name)
		if err != nil || got != tc.want {
			t.Errorf("globMatch(%q, %q) = %v, %v; want %v", tc.glob, tc.name, got, err, tc.want)
		}
	}
}
