// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Failure-budget vocabulary. The identity is the credential username, not a client
// address: the callout sits behind an ingress, so every client's server-visible
// address is the ingress pod, and keying a shared budget on it would let one
// attacker's bad cases lock out every client. A credential username is chosen by the
// caller but cannot be swapped for another tenant's, so counting failures per
// prefix throttles the credential under attack without punishing anyone else.
const (
	// AuthFailureKind names the failure counter bucket.
	AuthFailureKind = "auth_failure"
	// AuthLockKind names the temporary lock key.
	AuthLockKind = "auth_lock"

	// budgetKeyPrefix is this service's budget namespace. It is deliberately
	// not the submission service's source-key namespace: the identities differ,
	// so sharing a namespace would only invite reading one as the other.
	budgetKeyPrefix = "nats-auth-callout:key:"

	// unknownCredential is the placeholder used when no prefix was presented.
	unknownCredential = "unknown"
)

// CredentialKey returns the budget key for one credential username and kind.
func CredentialKey(username, kind string) string {
	username = strings.TrimSpace(username)
	if username == "" {
		username = unknownCredential
	}
	return budgetKeyPrefix + username + ":" + kind
}

// LockoutPolicy is the failure policy for client authentication. It bounds
// guessing against one credential; it is not a per-source network budget.
type LockoutPolicy struct {
	// LockoutDuration is how long a credential stays locked once it exceeds the budget.
	LockoutDuration time.Duration
	// RatePerMinute and Burst shape the failure counter.
	RatePerMinute float64
	Burst         int
}

// validate rejects a policy that cannot enforce anything.
func (p LockoutPolicy) validate() error {
	if p.LockoutDuration <= 0 {
		return fmt.Errorf("nats auth callout: lockout duration must be positive")
	}
	if p.RatePerMinute <= 0 {
		return fmt.Errorf("nats auth callout: failure rate must be positive")
	}
	if p.Burst <= 0 {
		return fmt.Errorf("nats auth callout: failure burst must be positive")
	}
	return nil
}

// Lockouts is the failure budget for client authentication attempts. The
// identity passed in is a credential username.
type Lockouts interface {
	// Locked reports whether the credential is temporarily locked.
	Locked(ctx context.Context, username string) (bool, error)
	// RecordFailure records one failed authentication. It reports whether the
	// credential is now locked, having exceeded the budget.
	RecordFailure(ctx context.Context, username string) (bool, error)
}

// MemoryLockouts is an in-process budget for development and tests. It is not
// shared with anything, so it must not be used where the shared budget matters.
type MemoryLockouts struct {
	policy LockoutPolicy
	now    func() time.Time

	mu       sync.Mutex
	failures map[string][]time.Time
	locks    map[string]time.Time
}

// NewMemoryLockouts returns an in-process budget with the given policy.
func NewMemoryLockouts(policy LockoutPolicy) (*MemoryLockouts, error) {
	if err := policy.validate(); err != nil {
		return nil, err
	}
	return &MemoryLockouts{
		policy:   policy,
		now:      time.Now,
		failures: make(map[string][]time.Time),
		locks:    make(map[string]time.Time),
	}, nil
}

// Locked implements Lockouts.
func (m *MemoryLockouts) Locked(_ context.Context, username string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := CredentialKey(username, AuthLockKind)
	expiresAt, ok := m.locks[key]
	if !ok {
		return false, nil
	}
	if !m.now().Before(expiresAt) {
		delete(m.locks, key)
		return false, nil
	}
	return true, nil
}

// RecordFailure implements Lockouts.
func (m *MemoryLockouts) RecordFailure(_ context.Context, username string) (bool, error) {
	now := m.now()
	window := time.Minute
	key := CredentialKey(username, AuthFailureKind)

	m.mu.Lock()
	defer m.mu.Unlock()
	recent := m.failures[key][:0]
	for _, at := range m.failures[key] {
		if now.Sub(at) < window {
			recent = append(recent, at)
		}
	}
	recent = append(recent, now)
	m.failures[key] = recent

	if len(recent) <= m.policy.Burst {
		return false, nil
	}
	m.locks[CredentialKey(username, AuthLockKind)] = now.Add(m.policy.LockoutDuration)
	return true, nil
}
