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
	if (issuerSeed == "") != (xkeySeed == "") {
		return fmt.Errorf("set both ISSUER_SEED and XKEY_SEED, or neither to generate new keys")
	}
	issuer, err := issuerKey(issuerSeed)
	if err != nil {
		return err
	}
	defer issuer.Wipe()
	xkey, err := curveKey(xkeySeed)
	if err != nil {
		return err
	}
	defer xkey.Wipe()

	issuerSeed, err = seedOf(issuer, issuerSeed, "issuer account")
	if err != nil {
		return err
	}
	xkeySeed, err = seedOf(xkey, xkeySeed, "xkey")
	if err != nil {
		return err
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

// issuerKey reads the issuer account key from its seed, or creates one when the seed is empty.
func issuerKey(seed string) (nkeys.KeyPair, error) {
	if seed == "" {
		key, err := nkeys.CreateAccount()
		if err != nil {
			return nil, fmt.Errorf("create issuer account key: %w", err)
		}
		return key, nil
	}
	key, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		return nil, fmt.Errorf("read issuer account seed: %w", err)
	}
	return key, nil
}

// curveKey reads the xkey from its seed, or creates one when the seed is empty.
func curveKey(seed string) (nkeys.KeyPair, error) {
	if seed == "" {
		key, err := nkeys.CreateCurveKeys()
		if err != nil {
			return nil, fmt.Errorf("create xkey: %w", err)
		}
		return key, nil
	}
	key, err := nkeys.FromCurveSeed([]byte(seed))
	if err != nil {
		return nil, fmt.Errorf("read xkey seed: %w", err)
	}
	return key, nil
}

// seedOf is the seed the key was read from, or the new key's seed when it was created.
func seedOf(key nkeys.KeyPair, seed, name string) (string, error) {
	if seed != "" {
		return seed, nil
	}
	raw, err := key.Seed()
	if err != nil {
		return "", fmt.Errorf("read %s seed: %w", name, err)
	}
	return string(raw), nil
}
