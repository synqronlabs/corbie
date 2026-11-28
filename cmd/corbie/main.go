// Command corbie is the core binary. Every core service is one of its subcommands; see
// core/ARCHITECTURE.md, "Services".
package main

import "corbie.sh/cmd/corbie/cli"

func main() {
	cli.Main("corbie", cli.Core())
}
