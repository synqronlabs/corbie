// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package identity holds who a request is: the tokens the control plane issues, sessions, the roles
// and their scopes, the principal a bearer token resolves to, and the security handler that
// authorizes each operation (docs/concepts/identity/api-tokens-and-scopes.md). The control plane is the only token issuer,
// and it stores every token only as a SHA-256 hash.
package identity

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
)

// The type prefix of each token the control plane issues, so secret scanners can recognize them.
const (
	PrefixSession  = "cbs_"
	PrefixAPIToken = "cbt_"
	PrefixInvite   = "cbi_"
	PrefixSignIn   = "cbc_"
)

// tokenBytes is the random part of a token: 256 bits.
const tokenBytes = 32

// NewToken returns a new random token with the prefix, and its hash, which is all that is stored.
func NewToken(prefix string) (token string, hash []byte, err error) {
	var raw [tokenBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", nil, fmt.Errorf("identity: generate token: %w", err)
	}
	token = prefix + base64.RawURLEncoding.EncodeToString(raw[:])
	return token, HashToken(token), nil
}

// HashToken is the stored form of a token: its SHA-256 digest.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// HasPrefix reports whether token looks like one the control plane issued with prefix.
func HasPrefix(token, prefix string) bool {
	return strings.HasPrefix(token, prefix) && len(token) > len(prefix)
}
