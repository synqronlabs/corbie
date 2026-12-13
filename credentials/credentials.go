// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package credentials hashes and verifies stored listener-credential secrets.
package credentials

import (
	"fmt"
	"strings"

	"corbie.sh/credentials/argon2id"
	bcrypthash "corbie.sh/credentials/bcrypt"
)

// Algorithm identifies the password-hashing algorithm used for a stored API
// key secret. It is persisted alongside hashes so verification can dispatch
// to the right backend.
type Algorithm string

// Supported listener-credential hashing algorithms and the default for new hashes.
// Existing hashes keep working when the default changes.
const (
	AlgorithmArgon2id Algorithm = "argon2id"
	AlgorithmBcrypt   Algorithm = "bcrypt"

	DefaultAlgorithm = AlgorithmArgon2id
)

// Hash hashes a secret with the default algorithm. An empty secret or
// backend failure returns an error.
func Hash(secret string) (string, error) {
	return HashWithAlgorithm(secret, DefaultAlgorithm)
}

// HashWithAlgorithm hashes a secret with the named algorithm, rejecting
// unknown algorithms instead of silently falling back.
func HashWithAlgorithm(secret string, algorithm Algorithm) (string, error) {
	switch algorithm {
	case AlgorithmArgon2id:
		return argon2id.Hash(secret)
	case AlgorithmBcrypt:
		return bcrypthash.Hash(secret)
	default:
		return "", fmt.Errorf("credentials: unsupported algorithm %q", algorithm)
	}
}

// Verify compares a secret against its encoded hash, dispatching on the
// hash's self-describing prefix. Unknown formats return an error rather
// than a false match.
func Verify(secret, encodedHash string) (bool, error) {
	algorithm, err := DetectAlgorithm(encodedHash)
	if err != nil {
		return false, fmt.Errorf("credentials: detect algorithm: %w", err)
	}

	switch algorithm {
	case AlgorithmArgon2id:
		return argon2id.Verify(secret, encodedHash)
	case AlgorithmBcrypt:
		return bcrypthash.Verify(secret, encodedHash)
	default:
		return false, fmt.Errorf("credentials: unsupported algorithm %q", algorithm)
	}
}

// DetectAlgorithm identifies the hashing algorithm from an encoded hash's
// prefix, returning an error for unrecognized formats.
func DetectAlgorithm(encodedHash string) (Algorithm, error) {
	switch {
	case strings.HasPrefix(encodedHash, "$argon2id$"):
		return AlgorithmArgon2id, nil
	case hasBcryptPrefix(encodedHash):
		return AlgorithmBcrypt, nil
	default:
		return "", fmt.Errorf("credentials: unrecognized hash format")
	}
}

func hasBcryptPrefix(encodedHash string) bool {
	return strings.HasPrefix(encodedHash, "$2a$") ||
		strings.HasPrefix(encodedHash, "$2b$") ||
		strings.HasPrefix(encodedHash, "$2x$") ||
		strings.HasPrefix(encodedHash, "$2y$")
}
