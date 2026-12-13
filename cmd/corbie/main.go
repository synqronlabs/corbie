// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Command corbie is the core binary. Every core service is one of its subcommands; see
// core/ARCHITECTURE.md, "Services".
package main

import "corbie.sh/cmd/corbie/cli"

func main() {
	cli.Main("corbie", cli.Core())
}
