// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package relaygrant signs and verifies the grants that let an edge agent fetch one task's
// smarthost credentials (core/docs/design/delivery.md, "Smarthost relays"). Accept signs a grant
// into each relay task; the control plane hands out credentials only for a grant that verifies and
// has not expired. A grant is HMAC-SHA256 over its encoded bytes, with a key from a ring so keys
// rotate: the active key signs, and every key verifies.
package relaygrant

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"uuid"

	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

// Why the control plane refuses a credential request, in RelayCredentialResponse.refusal. The
// agent fails a task whose relay is inactive and defers it on any other refusal: another attempt,
// perhaps from another agent, may be answered.
const (
	RefusalInvalidGrant  = "invalid_grant"
	RefusalNotAuthorized = "not_authorized"
	RefusalRelayInactive = "relay_inactive"
	RefusalUnavailable   = "unavailable"
)

// ErrInvalid is returned for a grant that does not verify, cannot be read, or has expired.
var ErrInvalid = errors.New("relaygrant: invalid grant")

// minKeyBytes is the shortest key the ring accepts.
const minKeyBytes = 32

// Grant names the one task whose relay credentials its holder may fetch.
type Grant struct {
	TenantID uuid.UUID
	RelayRef string
	TaskID   string
	Expires  time.Time
}

// Keys is a key ring: the active key's ID, and every key by ID.
type Keys struct {
	ActiveKID string
	Keys      map[string][]byte
}

// Signer signs and verifies grants.
type Signer struct {
	active string
	keys   map[string][]byte
}

// NewSigner returns a Signer over the ring. Every key must be at least 32 bytes, and the active
// key must be in the ring.
func NewSigner(ring Keys) (*Signer, error) {
	if _, ok := ring.Keys[ring.ActiveKID]; !ok || ring.ActiveKID == "" {
		return nil, fmt.Errorf("relaygrant: the active key %q is not in the ring", ring.ActiveKID)
	}
	keys := make(map[string][]byte, len(ring.Keys))
	for kid, key := range ring.Keys {
		if len(key) < minKeyBytes {
			return nil, fmt.Errorf("relaygrant: key %q is shorter than %d bytes", kid, minKeyBytes)
		}
		keys[kid] = append([]byte(nil), key...)
	}
	return &Signer{active: ring.ActiveKID, keys: keys}, nil
}

// Sign returns the signed grant.
func (s *Signer) Sign(grant Grant) (*events.SignedRelayGrant, error) {
	if grant.TenantID == uuid.Nil() || strings.TrimSpace(grant.RelayRef) == "" || strings.TrimSpace(grant.TaskID) == "" || grant.Expires.IsZero() {
		return nil, errors.New("relaygrant: a grant needs a tenant, a relay, a task, and an expiry")
	}
	encoded, err := proto.Marshal(&events.RelayGrant{
		TenantId: grant.TenantID.String(), RelayRef: grant.RelayRef, TaskId: grant.TaskID,
		ExpiresAtUnixMs: grant.Expires.UnixMilli(),
	})
	if err != nil {
		return nil, fmt.Errorf("relaygrant: encode: %w", err)
	}
	return &events.SignedRelayGrant{Grant: encoded, Kid: s.active, Mac: mac(s.keys[s.active], encoded)}, nil
}

// Verify returns the grant signed has, if a key of the ring made it and it has not expired at now.
func (s *Signer) Verify(signed *events.SignedRelayGrant, now time.Time) (Grant, error) {
	key, ok := s.keys[signed.GetKid()]
	if !ok || !hmac.Equal(mac(key, signed.GetGrant()), signed.GetMac()) {
		return Grant{}, ErrInvalid
	}
	var decoded events.RelayGrant
	if err := proto.Unmarshal(signed.GetGrant(), &decoded); err != nil {
		return Grant{}, ErrInvalid
	}
	tenantID, err := uuid.Parse(decoded.GetTenantId())
	if err != nil {
		return Grant{}, ErrInvalid
	}
	grant := Grant{TenantID: tenantID, RelayRef: decoded.GetRelayRef(), TaskID: decoded.GetTaskId(),
		Expires: time.UnixMilli(decoded.GetExpiresAtUnixMs()).UTC()}
	if !now.Before(grant.Expires) {
		return Grant{}, fmt.Errorf("%w: expired", ErrInvalid)
	}
	return grant, nil
}

func mac(key, data []byte) []byte {
	h := hmac.New(sha256.New, key)
	_, _ = h.Write([]byte("corbie relay grant v1\x00"))
	_, _ = h.Write(data)
	return h.Sum(nil)
}
