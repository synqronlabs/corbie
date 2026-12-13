// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Command openapipolicy generates the control plane's operation policy table from the contract, so
// that authorization and the hold middleware read each operation's policy from the one place it is
// declared rather than from a hand-kept copy. It reads every operation reachable from the root and
// writes a Go file to the generated package with, per operationId, its method and whether it is
// workspace-bound (x-tenant-bound), bound to a signed-in person outside any workspace
// (x-user-bound), platform-only (x-platform-only), or public (an empty security list), and its
// required scopes (x-required-scopes).
//
// Generation fails, rather than guessing, when an operation is not exactly one of the four kinds,
// when a bound or platform operation names no scopes, or when an operationId repeats.
//
// Usage:
//
//	openapipolicy -root openapi/openapi.yaml -out controlplane/api/gen/oas_policy_gen.go
package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	root := flag.String("root", "openapi/openapi.yaml", "the contract's root document")
	out := flag.String("out", "controlplane/api/gen/oas_policy_gen.go", "the Go file to write")
	pkg := flag.String("package", "gen", "the generated file's package")
	flag.Parse()

	policies, err := read(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openapipolicy:", err)
		os.Exit(1)
	}
	source, err := render(*pkg, policies)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openapipolicy:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*out, source, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "openapipolicy:", err)
		os.Exit(1)
	}
	fmt.Printf("openapipolicy: %d operations\n", len(policies))
}
