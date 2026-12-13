// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Command edgekey prints a new edge agent nkey seed and public key, for an agent seeded directly
// into the database rather than enrolled through the control plane, which writes the same pair.
package main

import (
	"fmt"
	"os"

	"github.com/nats-io/nkeys"
)

func main() {
	pair, err := nkeys.CreateUser()
	if err != nil {
		fmt.Fprintln(os.Stderr, "edgekey:", err)
		os.Exit(1)
	}
	seed, err := pair.Seed()
	if err != nil {
		fmt.Fprintln(os.Stderr, "edgekey:", err)
		os.Exit(1)
	}
	public, err := pair.PublicKey()
	if err != nil {
		fmt.Fprintln(os.Stderr, "edgekey:", err)
		os.Exit(1)
	}
	fmt.Printf("EDGE_SEED=%s\nEDGE_PUBLIC_KEY=%s\n", seed, public)
}
