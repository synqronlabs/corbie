// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Command checklimits compares the function-limit findings of golangci-lint with the limits
// baseline, so that code copied from mxRaven can keep its existing violations until its refactor
// lands while any new violation fails (core/docs/style.md, "Limits enforced in CI").
//
// It reads golangci-lint's JSON report on standard input. Each finding is keyed by file, enclosing
// function, and linter rather than by line, so editing code above a baselined function does not
// disturb the baseline. It fails on a finding missing from the baseline and on a baseline entry no
// finding matches, so the baseline only shrinks.
//
// Usage:
//
//	golangci-lint run -c .golangci-limits.yml --output.json.path stdout ./... |
//		checklimits [-baseline .limits-baseline]
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
)

func main() {
	baselinePath := flag.String("baseline", ".limits-baseline", "the limits baseline file")
	root := flag.String("root", ".", "module root the report's relative paths are under")
	flag.Parse()

	problems, err := run(os.Stdin, *baselinePath, *root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "checklimits:", err)
		os.Exit(2)
	}
	for _, p := range problems {
		fmt.Println(p)
	}
	if len(problems) > 0 {
		fmt.Fprintf(os.Stderr, "checklimits: %d problem(s); split the function. Only a copy commit "+
			"baselines one, for a function it copied (core/docs/style.md)\n", len(problems))
		os.Exit(1)
	}
}

// run returns one line per finding missing from the baseline and per stale baseline entry.
func run(report io.Reader, baselinePath, root string) ([]string, error) {
	issues, err := decodeReport(report)
	if err != nil {
		return nil, err
	}
	found, err := keyIssues(issues, root)
	if err != nil {
		return nil, err
	}
	baseline, err := loadBaseline(baselinePath)
	if err != nil {
		return nil, err
	}

	var problems []string
	for _, k := range sortedKeys(found) {
		if _, ok := baseline[k]; !ok {
			problems = append(problems, fmt.Sprintf("%s: %s", found[k], k))
		}
	}
	for _, k := range sortedKeys(baseline) {
		if _, ok := found[k]; !ok {
			problems = append(problems, fmt.Sprintf(
				"%s:%d: baseline entry is within the limits now; remove it: %s", baselinePath, baseline[k], k))
		}
	}
	return problems, nil
}
