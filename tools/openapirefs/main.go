// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Command openapirefs fails when the control-plane contract has a $ref that ogen must not follow.
// ogen resolves local files and remote URLs through one resolver, so its parser allows remote
// references; this check runs before generation and permits only references to files inside the
// contract's directory. It walks every document reachable from the root and reports each $ref
// that is not a string, names a URL or an absolute path, does not resolve to a file, or escapes the
// directory, and each document that is not valid YAML.
//
// Usage:
//
//	openapirefs [-root openapi.yaml]
package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	root := flag.String("root", "openapi/openapi.yaml", "the contract's root document")
	flag.Parse()

	visited, problems, err := check(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openapirefs:", err)
		os.Exit(2)
	}
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
	fmt.Printf("openapirefs: %d YAML files, every $ref inside the contract\n", visited)
}
