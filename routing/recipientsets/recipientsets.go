// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientsets

import (
	"fmt"
	"strings"
	"sync"

	"corbie.sh/mail/mailaddr"
)

// Source tests membership of normalized addresses in named
// recipient sets. Implementations must normalize addresses the same way as
// snapshots and return false (not an error) for unknown sets or malformed
// addresses; only source-load failures are errors.
type Source interface {
	Contains(setRef string, address string) (bool, error)
	AnyContains(setRef string, addresses []string) (bool, error)
}

// Snapshot is an in-memory, case-normalized membership index of
// set references to member addresses. It is safe for concurrent reads after
// construction but must not be mutated while in use.
type Snapshot map[string]map[string]struct{}

type lazySource struct {
	load     func() (Snapshot, error)
	once     sync.Once
	snapshot Snapshot
	err      error
}

// SnapshotFromAddresses builds a normalized snapshot from fixture
// address lists, rejecting empty set references and invalid email addresses
// so misconfigured fixtures fail at load time rather than at match time.
func SnapshotFromAddresses(
	fixtures map[string][]string,
) (Snapshot, error) {
	snapshot := make(Snapshot, len(fixtures))
	for rawSetRef, addresses := range fixtures {
		setRef := strings.TrimSpace(rawSetRef)
		if setRef == "" {
			return nil, fmt.Errorf("recipient set reference must not be empty")
		}
		members := make(map[string]struct{}, len(addresses))
		for index, address := range addresses {
			normalized, ok := NormalizeAddress(address)
			if !ok {
				return nil, fmt.Errorf(
					"recipient_sets.%s[%d] must be a valid email address",
					setRef,
					index,
				)
			}
			members[normalized] = struct{}{}
		}
		snapshot[setRef] = members
	}
	return snapshot, nil
}

// NewLazySource returns a Source that loads its snapshot
// once on first use and reuses it afterwards. A nil loader yields an empty
// snapshot; loader errors are returned on every lookup.
func NewLazySource(load func() (Snapshot, error)) Source {
	return &lazySource{load: load}
}

// CloneSnapshot returns a deep copy of a snapshot so callers can
// safely retain or mutate the result without affecting the source. An empty
// or nil snapshot yields an empty non-nil snapshot.
func CloneSnapshot(snapshot Snapshot) Snapshot {
	if len(snapshot) == 0 {
		return Snapshot{}
	}
	clone := make(Snapshot, len(snapshot))
	for setRef, members := range snapshot {
		memberClone := make(map[string]struct{}, len(members))
		for address := range members {
			memberClone[address] = struct{}{}
		}
		clone[setRef] = memberClone
	}
	return clone
}

// Contains reports whether a normalized address is a member of the named set.
// Unknown sets, empty references, and malformed addresses report false without
// an error; only the underlying source failure is an error.
func (s Snapshot) Contains(setRef string, address string) (bool, error) {
	setRef = strings.TrimSpace(setRef)
	if setRef == "" {
		return false, nil
	}
	normalizedAddress, ok := NormalizeAddress(address)
	if !ok {
		return false, nil
	}
	members, ok := s[setRef]
	if !ok {
		return false, nil
	}
	_, ok = members[normalizedAddress]
	return ok, nil
}

// AnyContains reports whether any of the given addresses is a member of the
// named set, stopping at the first match. It inherits the false-on-unknown
// semantics of Contains.
func (s Snapshot) AnyContains(setRef string, addresses []string) (bool, error) {
	for _, address := range addresses {
		contains, err := s.Contains(setRef, address)
		if err != nil {
			return false, err
		}
		if contains {
			return true, nil
		}
	}
	return false, nil
}

// Contains reports whether address is a member of the referenced recipient set.
func (s *lazySource) Contains(setRef string, address string) (bool, error) {
	snapshot, err := s.get()
	if err != nil {
		return false, err
	}
	return snapshot.Contains(setRef, address)
}

// AnyContains reports whether any of addresses is a member of the referenced recipient set.
func (s *lazySource) AnyContains(setRef string, addresses []string) (bool, error) {
	snapshot, err := s.get()
	if err != nil {
		return false, err
	}
	return snapshot.AnyContains(setRef, addresses)
}

func (s *lazySource) get() (Snapshot, error) {
	s.once.Do(func() {
		if s.load == nil {
			s.snapshot = Snapshot{}
			return
		}
		s.snapshot, s.err = s.load()
		if s.snapshot == nil {
			s.snapshot = Snapshot{}
		}
	})
	return s.snapshot, s.err
}

// NormalizeAddress returns the provider-canonical membership key
// for an address, or false when the value is not a valid plain mailbox. Both
// the stored snapshot and the runtime recipient are normalized through this
// function so provider-equivalent addresses (Gmail dot variants, subaddress
// tags, domain aliases) match without an exact-string correspondence.
func NormalizeAddress(value string) (string, bool) {
	mailbox, err := mailaddr.ParseEnvelope(value)
	if err != nil {
		return "", false
	}
	normalized := mailaddr.CanonicalString(mailbox)
	if normalized == "" {
		return "", false
	}
	return normalized, true
}
