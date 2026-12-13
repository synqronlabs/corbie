// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package uuidutil provides the name-based UUIDs Corbie uses as deterministic idempotency keys.
// The Go 1.27 standard library uuid package has random and time-ordered constructors but no
// name-based one, so this package implements RFC 9562 version 5 without another UUID dependency.
package uuidutil

import (
	"crypto/sha1" //nolint:gosec // G505: RFC 9562 version 5 is defined over SHA-1.
	"uuid"
)

// The RFC 9562 namespace UUIDs.
var (
	NameSpaceDNS  = uuid.MustParse("6ba7b810-9dad-11d1-80b4-00c04fd430c8")
	NameSpaceURL  = uuid.MustParse("6ba7b811-9dad-11d1-80b4-00c04fd430c8")
	NameSpaceOID  = uuid.MustParse("6ba7b812-9dad-11d1-80b4-00c04fd430c8")
	NameSpaceX500 = uuid.MustParse("6ba7b814-9dad-11d1-80b4-00c04fd430c8")
)

// NewSHA1 returns the RFC 9562 version 5 UUID of data in space.
func NewSHA1(space uuid.UUID, data []byte) uuid.UUID {
	hash := sha1.New() //nolint:gosec // G401: required by RFC 9562 version 5.
	_, _ = hash.Write(space[:])
	_, _ = hash.Write(data)
	var id uuid.UUID
	copy(id[:], hash.Sum(nil))
	id[6] = (id[6] & 0x0f) | 0x50 // version 5
	id[8] = (id[8] & 0x3f) | 0x80 // RFC 4122 variant
	return id
}
