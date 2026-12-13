// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Command devscript compiles a routing script for the local seed and prints the revision fields
// as JSON. It is not part of the service runtime: deploy/local uses it to publish the routing
// script that the local MTA test exercises. Production publishes scripts through the control
// plane when that resource lands.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/luabox"
	"corbie.sh/routing/policy"
)

type resolver struct{}

func (resolver) Resolve(_ context.Context, _ policy.DepKind, name string) (string, error) {
	return "local-" + name, nil
}

func main() {
	source := flag.String("source", "", "Lua source to compile")
	listenerType := flag.String("listener-type", mailfacts.ListenerMTA, "listener type")
	flag.Parse()
	if *source == "" {
		fmt.Fprintln(os.Stderr, "devscript: -source is required")
		os.Exit(2)
	}
	engine, err := luabox.NewEngine(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, "devscript:", err)
		os.Exit(1)
	}
	defer func() { _ = engine.Close(context.Background()) }()
	report, err := policy.Validate(context.Background(), engine, *source, *listenerType, resolver{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "devscript:", err)
		os.Exit(1)
	}
	if !report.Valid() {
		for _, diagnostic := range report.Diagnostics {
			fmt.Fprintf(os.Stderr, "devscript: %s:%d:%d: %s\n", *listenerType, diagnostic.Line, diagnostic.Column, diagnostic.Message)
		}
		os.Exit(1)
	}
	out := map[string]any{
		"bytecode":       base64.StdEncoding.EncodeToString(report.Bytecode),
		"source_sha256":  report.SourceSHA256,
		"schema_version": report.SchemaVersion,
		"dependencies":   report.Dependencies,
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		fmt.Fprintln(os.Stderr, "devscript:", err)
		os.Exit(1)
	}
}
