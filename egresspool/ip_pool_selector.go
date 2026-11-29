package egresspool

import (
	"errors"
	"fmt"
	"hash/fnv"
	"strings"

	db "corbie.sh/store/postgres/gen"
)

// Mail stream types eligible for IP pool selection. Callers prefilter pools
// for the requested stream type before selection.
const (
	StreamTypeTransactional = "transactional"
	StreamTypeMarketing     = "marketing"
	StreamTypeSystem        = "system"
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

// SelectIPPool deterministically maps a recipient address and stream type onto
// one pool from the caller-supplied eligible candidate set.
//
// The caller is responsible for prefiltering pools for the requested stream
// type and passing them in canonical order from the data layer.
func SelectIPPool(recipientAddress, streamType string, pools []db.IpPool) (db.IpPool, error) {
	normalizedRecipient := normalizeRecipientAddress(recipientAddress)
	if normalizedRecipient == "" {
		return db.IpPool{}, ErrEmptyRecipientAddress
	}

	normalizedStreamType, err := normalizeStreamType(streamType)
	if err != nil {
		return db.IpPool{}, err
	}

	if len(pools) == 0 {
		return db.IpPool{}, fmt.Errorf("%w for stream type %q", ErrNoEligibleIPPools, normalizedStreamType)
	}

	hasher := fnv.New64a()
	_, _ = hasher.Write([]byte(normalizedStreamType))
	_, _ = hasher.Write([]byte{0})
	_, _ = hasher.Write([]byte(normalizedRecipient))

	selectedIndex := int(hasher.Sum64() % uint64(len(pools))) // #nosec G115 -- result is a modulo of the pool count
	return pools[selectedIndex], nil
}

func normalizeRecipientAddress(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func normalizeStreamType(value string) (string, error) {
	switch normalized := strings.ToLower(strings.TrimSpace(value)); normalized {
	case StreamTypeTransactional, StreamTypeMarketing, StreamTypeSystem:
		return normalized, nil
	default:
		return "", fmt.Errorf("%w %q", ErrInvalidStreamType, value)
	}
}
