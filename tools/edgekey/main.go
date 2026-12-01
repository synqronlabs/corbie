// Command edgekey prints a new edge agent nkey seed and public key. It exists for the local
// overlay, which must write a 0600 seed file and the matching credential_ref into its seed
// database; production enrollment writes the same pair through the control plane.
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
