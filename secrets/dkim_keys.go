// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package secrets

// DKIMKeyPairSet holds two RSA DKIM key pairs (private PEMs plus their DNS
// TXT records) so selectors rotate without downtime.
//
// Selector1PrivateKeyPEM and Selector2PrivateKeyPEM hold the active (s1) and
// staging (s2) selectors' RSA private keys in PEM form. Selector1TXT and
// Selector2TXT hold the DNS TXT records publishing their public keys.
type DKIMKeyPairSet struct {
	Selector1PrivateKeyPEM string
	Selector2PrivateKeyPEM string
	Selector1TXT           string
	Selector2TXT           string
}
