// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package natskeys generates and derives the NATS auth callout key material.
//
// It depends only on the nkeys library so the staging secrets script can run it
// without the repository's generated sources, which a fresh checkout or a
// deployment job does not have.
package natskeys

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nats-io/nkeys"
)

// WriteKeys prints the callout's signing and sealing key material in a
// shell-assignable form.
//
// With ISSUER_SEED and XKEY_SEED unset it generates fresh material, which is how
// an environment is first bootstrapped. With both set it derives the public keys
// from those seeds, which is how reconciliation and rotation rebuild the server
// configuration without holding a second copy of the public half that could
// drift. Setting only one is an error rather than a silent partial regenerate.
func WriteKeys(w io.Writer) error {
	issuerSeed := strings.TrimSpace(os.Getenv("ISSUER_SEED"))
	xkeySeed := strings.TrimSpace(os.Getenv("XKEY_SEED"))

	var issuer, xkey nkeys.KeyPair
	var err error
	switch {
	case issuerSeed == "" && xkeySeed == "":
		issuer, err = nkeys.CreateAccount()
		if err != nil {
			return fmt.Errorf("create issuer account key: %w", err)
		}
		defer issuer.Wipe()
		xkey, err = nkeys.CreateCurveKeys()
		if err != nil {
			return fmt.Errorf("create xkey: %w", err)
		}
		defer xkey.Wipe()
	case issuerSeed == "" || xkeySeed == "":
		return fmt.Errorf("set both ISSUER_SEED and XKEY_SEED, or neither to generate new keys")
	default:
		issuer, err = nkeys.FromSeed([]byte(issuerSeed))
		if err != nil {
			return fmt.Errorf("read issuer account seed: %w", err)
		}
		defer issuer.Wipe()
		xkey, err = nkeys.FromCurveSeed([]byte(xkeySeed))
		if err != nil {
			return fmt.Errorf("read xkey seed: %w", err)
		}
		defer xkey.Wipe()
	}

	if issuerSeed == "" {
		seed, err := issuer.Seed()
		if err != nil {
			return fmt.Errorf("read issuer account seed: %w", err)
		}
		issuerSeed = string(seed)
	}
	if xkeySeed == "" {
		seed, err := xkey.Seed()
		if err != nil {
			return fmt.Errorf("read xkey seed: %w", err)
		}
		xkeySeed = string(seed)
	}

	issuerPublic, err := issuer.PublicKey()
	if err != nil {
		return fmt.Errorf("read issuer account public key: %w", err)
	}
	xkeyPublic, err := xkey.PublicKey()
	if err != nil {
		return fmt.Errorf("read xkey public key: %w", err)
	}

	if _, err := fmt.Fprintf(w,
		"ISSUER_SEED=%s\nISSUER_PUBLIC=%s\nXKEY_SEED=%s\nXKEY_PUBLIC=%s\n",
		issuerSeed, issuerPublic, xkeySeed, xkeyPublic); err != nil {
		return fmt.Errorf("write key material: %w", err)
	}
	return nil
}
