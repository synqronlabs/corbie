// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package egresspool

import (
	"bytes"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"strings"

	"uuid"

	db "corbie.sh/store/postgres/gen"
)

// Mail stream types eligible for IP pool selection. Callers prefilter pools
// for the requested stream type before selection. Relay is a pool's stream
// type only: it carries tasks to workspace smarthosts, whatever their
// message's own stream type.
const (
	StreamTypeTransactional = "transactional"
	StreamTypeMarketing     = "marketing"
	StreamTypeSystem        = "system"
	StreamTypeRelay         = "relay"
)

var (
	// ErrEmptyRecipientAddress is returned when pool selection gets no
	// recipient to hash deterministically.
	ErrEmptyRecipientAddress = errors.New("recipient address is required")
	// ErrInvalidStreamType is returned when the stream type is not a known
	// mail stream for pool selection.
	ErrInvalidStreamType = errors.New("invalid stream type")
	// ErrNoEligibleIPPools is returned when no candidate pool matches the
	// requested stream type.
	ErrNoEligibleIPPools = errors.New("no eligible ip pools")
)

// Candidate is an eligible pool with its effective weight: its stored weight times the average
// warmth of its active IPs, never below 5% of the weight (the ip_pool_warmth view in
// store/postgres/migrations/00010_warmup_idle_and_warmth.sql).
type Candidate = db.ListIPPoolsByStreamTypeRow

// SelectIPPool deterministically maps a recipient address and stream type onto
// one pool from the caller-supplied eligible candidate set, in proportion to the
// pools' effective weights.
//
// It uses weighted rendezvous hashing: every pool scores the recipient, and the
// highest score wins. A pool's share of recipients is its weight over the total,
// the order the pools come in does not matter, and adding or removing a pool
// moves only the recipients that pool gains or loses, so a new provider's pool
// can take a small share and ramp up as its IPs warm
// (core/docs/design/delivery.md, "Pools and queues").
func SelectIPPool(recipientAddress, streamType string, pools []Candidate) (db.IpPool, error) {
	normalizedRecipient := normalizeRecipientAddress(recipientAddress)
	if normalizedRecipient == "" {
		return db.IpPool{}, ErrEmptyRecipientAddress
	}

	normalizedStreamType, err := normalizeStreamType(streamType)
	if err != nil {
		return db.IpPool{}, err
	}

	var (
		best      db.IpPool
		bestScore float64
		found     bool
	)
	for _, candidate := range pools {
		if candidate.EffectiveWeight <= 0 {
			continue
		}
		pool := candidate.IpPool
		score := poolScore(normalizedStreamType, normalizedRecipient, pool.ID, candidate.EffectiveWeight)
		if !found || score > bestScore ||
			(score == bestScore && bytes.Compare(pool.ID[:], best.ID[:]) < 0) {
			best, bestScore, found = pool, score, true
		}
	}
	if !found {
		return db.IpPool{}, fmt.Errorf("%w for stream type %q", ErrNoEligibleIPPools, normalizedStreamType)
	}
	return best, nil
}

// poolScore is the pool's weighted rendezvous score for a recipient: its weight
// divided by -ln(u), where u is a uniform value in (0, 1) hashed from the stream
// type, the recipient, and the pool's ID.
func poolScore(streamType, recipient string, poolID uuid.UUID, weight float64) float64 {
	hasher := fnv.New64a()
	_, _ = hasher.Write([]byte(streamType))
	_, _ = hasher.Write([]byte{0})
	_, _ = hasher.Write([]byte(recipient))
	_, _ = hasher.Write([]byte{0})
	_, _ = hasher.Write(poolID[:])
	u := (float64(mix64(hasher.Sum64())>>11) + 0.5) / (1 << 53)
	return weight / -math.Log(u)
}

// mix64 is the splitmix64 finalizer. FNV-1a spreads its last bytes poorly into
// the high bits, which u is taken from.
func mix64(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	return x ^ x>>31
}

func normalizeRecipientAddress(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func normalizeStreamType(value string) (string, error) {
	switch normalized := strings.ToLower(strings.TrimSpace(value)); normalized {
	case StreamTypeTransactional, StreamTypeMarketing, StreamTypeSystem, StreamTypeRelay:
		return normalized, nil
	default:
		return "", fmt.Errorf("%w %q", ErrInvalidStreamType, value)
	}
}
