// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Command checkboundary fails when a source, schema, template, configuration, or test-fixture file
// under core contains a commercial term. The open core must not name the hosted product's
// commercial concepts (core/ARCHITECTURE.md, "Boundary checks").
//
// Identifiers are split into words at underscores, punctuation, and case changes, so
// billing_status, BillableMetric, and paddle-go-sdk all match. A term matches a word it prefixes,
// which also covers plurals. The terms live in .boundary-terms and the reviewed exceptions in
// .boundary-allow, both at the core root, so this file names no term itself.
//
// Usage:
//
//	checkboundary [-root dir]
package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	root := flag.String("root", ".", "the core module root")
	flag.Parse()

	problems, err := run(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "checkboundary:", err)
		os.Exit(2)
	}
	for _, p := range problems {
		fmt.Println(p)
	}
	if len(problems) > 0 {
		fmt.Fprintf(os.Stderr, "checkboundary: %d problem(s); see core/ARCHITECTURE.md, \"Boundary checks\"\n",
			len(problems))
		os.Exit(1)
	}
}

// run scans root and returns one line per finding and per stale allow entry.
func run(root string) ([]string, error) {
	terms, err := loadTerms(root)
	if err != nil {
		return nil, err
	}
	allow, err := loadAllow(root)
	if err != nil {
		return nil, err
	}
	findings, err := scanTree(root, terms)
	if err != nil {
		return nil, err
	}

	var problems []string
	for _, f := range findings {
		if allow.permits(f) {
			continue
		}
		problems = append(problems,
			fmt.Sprintf("%s:%d: commercial term %q in %q", f.path, f.line, f.term, f.text))
	}
	for _, e := range allow.unused() {
		problems = append(problems, fmt.Sprintf("%s:%d: allow entry matches nothing; remove it: %s | %s",
			allowFile, e.line, e.glob, e.term))
	}
	return problems, nil
}
