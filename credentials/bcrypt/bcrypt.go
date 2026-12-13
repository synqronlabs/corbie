// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package bcrypt provides bcrypt hashes for listener credential secrets.
package bcrypt

import (
	"errors"
	"fmt"

	xbcrypt "golang.org/x/crypto/bcrypt"
)

// DefaultCost is the bcrypt work factor applied to new listener credential hashes.
const DefaultCost = 12

// Hash hashes a secret with DefaultCost. An empty secret returns an error.
func Hash(secret string) (string, error) {
	return HashWithCost(secret, DefaultCost)
}

// HashWithCost hashes a secret with an explicit bcrypt cost, rejecting costs
// outside the library's min/max range.
func HashWithCost(secret string, cost int) (string, error) {
	if secret == "" {
		return "", fmt.Errorf("bcrypt: secret is empty")
	}
	if cost < xbcrypt.MinCost || cost > xbcrypt.MaxCost {
		return "", fmt.Errorf("bcrypt: cost %d outside [%d, %d]", cost, xbcrypt.MinCost, xbcrypt.MaxCost)
	}

	encodedHash, err := xbcrypt.GenerateFromPassword([]byte(secret), cost)
	if err != nil {
		return "", fmt.Errorf("bcrypt: generate hash: %w", err)
	}

	return string(encodedHash), nil
}

// Verify compares a secret against its bcrypt hash, returning false (no
// error) on mismatch and an error only for malformed hashes or backend
// failures.
func Verify(secret, encodedHash string) (bool, error) {
	err := xbcrypt.CompareHashAndPassword([]byte(encodedHash), []byte(secret))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, xbcrypt.ErrMismatchedHashAndPassword) {
		return false, nil
	}

	return false, fmt.Errorf("bcrypt: compare hash: %w", err)
}
