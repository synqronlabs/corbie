// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package argon2id provides self-describing Argon2id hashes for listener credential secrets.
package argon2id

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"math"
	"runtime"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Params tunes the Argon2id memory, time, parallelism, and output lengths.
// Zero values are invalid; use DefaultParams as a starting point.
type Params struct {
	Memory      uint32
	Time        uint32
	Parallelism uint8
	SaltLength  uint32
	KeyLength   uint32
}

// DefaultParams is the production Argon2id cost profile for listener credential secrets:
// 64 MiB memory, 3 passes, capped parallelism, 16-byte salt, 32-byte key.
var DefaultParams = Params{
	Memory:      64 * 1024,
	Time:        3,
	Parallelism: defaultParallelism(),
	SaltLength:  16,
	KeyLength:   32,
}

// Hash hashes a secret with DefaultParams, returning a self-describing
// $argon2id$ string. An empty secret returns an error.
func Hash(secret string) (string, error) {
	return HashWithParams(secret, DefaultParams)
}

// HashWithParams hashes a secret with explicit params after validating them,
// returning a self-describing $argon2id$ string.
func HashWithParams(secret string, params Params) (string, error) {
	if secret == "" {
		return "", fmt.Errorf("argon2id: secret is empty")
	}
	if err := validateParams(params); err != nil {
		return "", fmt.Errorf("argon2id: invalid params: %w", err)
	}

	salt := make([]byte, params.SaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("argon2id: read salt: %w", err)
	}

	checksum := argon2.IDKey([]byte(secret), salt, params.Time, params.Memory, params.Parallelism, params.KeyLength)

	return fmt.Sprintf(
		"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		params.Memory,
		params.Time,
		params.Parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(checksum),
	), nil
}

// Verify compares a secret against its encoded Argon2id hash in constant
// time, returning false (no error) on mismatch and an error only for
// malformed hashes.
func Verify(secret, encodedHash string) (bool, error) {
	params, salt, expectedChecksum, err := parseEncodedHash(encodedHash)
	if err != nil {
		return false, err
	}

	actualChecksum := argon2.IDKey([]byte(secret), salt, params.Time, params.Memory, params.Parallelism, params.KeyLength)
	return subtle.ConstantTimeCompare(actualChecksum, expectedChecksum) == 1, nil
}

func parseEncodedHash(encodedHash string) (Params, []byte, []byte, error) {
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 6 {
		return Params{}, nil, nil, fmt.Errorf("argon2id: parse hash: unexpected segment count %d", len(parts))
	}
	if parts[1] != "argon2id" {
		return Params{}, nil, nil, fmt.Errorf("argon2id: parse hash: unexpected variant %q", parts[1])
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil {
		return Params{}, nil, nil, fmt.Errorf("argon2id: parse version: %w", err)
	}
	if version != argon2.Version {
		return Params{}, nil, nil, fmt.Errorf("argon2id: unsupported version %d", version)
	}

	var params Params
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &params.Memory, &params.Time, &params.Parallelism); err != nil {
		return Params{}, nil, nil, fmt.Errorf("argon2id: parse params: %w", err)
	}

	decoder := base64.RawStdEncoding.Strict()
	salt, err := decoder.DecodeString(parts[4])
	if err != nil {
		return Params{}, nil, nil, fmt.Errorf("argon2id: decode salt: %w", err)
	}
	checksum, err := decoder.DecodeString(parts[5])
	if err != nil {
		return Params{}, nil, nil, fmt.Errorf("argon2id: decode checksum: %w", err)
	}

	// The PHC format carries no length prefix, so bound the decoded salt and
	// key before narrowing them to the uint32 Params fields. validateParams
	// only enforces minimums.
	saltLength := len(salt)
	if saltLength > math.MaxUint16 {
		return Params{}, nil, nil, fmt.Errorf("argon2id: salt length %d exceeds the supported maximum", saltLength)
	}
	keyLength := len(checksum)
	if keyLength > math.MaxUint16 {
		return Params{}, nil, nil, fmt.Errorf("argon2id: key length %d exceeds the supported maximum", keyLength)
	}

	params.SaltLength = uint32(saltLength)
	params.KeyLength = uint32(keyLength)
	if err := validateParams(params); err != nil {
		return Params{}, nil, nil, fmt.Errorf("argon2id: invalid parsed params: %w", err)
	}

	return params, salt, checksum, nil
}

func validateParams(params Params) error {
	switch {
	case params.Memory == 0:
		return fmt.Errorf("memory must be greater than zero")
	case params.Time == 0:
		return fmt.Errorf("time must be greater than zero")
	case params.Parallelism == 0:
		return fmt.Errorf("parallelism must be greater than zero")
	case params.SaltLength < 8:
		return fmt.Errorf("salt length must be at least 8 bytes")
	case params.KeyLength < 16:
		return fmt.Errorf("key length must be at least 16 bytes")
	default:
		return nil
	}
}

func defaultParallelism() uint8 {
	parallelism := runtime.GOMAXPROCS(0)
	if parallelism < 1 {
		return 1
	}
	if parallelism > 4 {
		parallelism = 4
	}
	return uint8(parallelism)
}
