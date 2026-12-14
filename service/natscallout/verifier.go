// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"corbie.sh/credentials"
)

// Listener types that may carry an listener credential. They mirror the control-plane
// listener types: submission listeners are outbound, MTA listeners are inbound.
const (
	// ListenerTypeSubmission is an outbound submission listener.
	ListenerTypeSubmission = "submission"
	// ListenerTypeMTA is an inbound MTA listener.
	ListenerTypeMTA = "mta"
)

// Verification refusals. They are intentionally coarse: the response sent back
// to the server must not tell a caller whether the prefix, the secret, or the
// listener setting was wrong.
var (
	// ErrInvalidCredentials means the presented key matched no listener credential.
	ErrInvalidCredentials = errors.New("invalid credentials")
	// ErrAmbiguousCredentials means the prefix matched more than one verifiable key.
	ErrAmbiguousCredentials = errors.New("ambiguous credentials")
	// ErrNotificationsDisabled means the listener has no enabled notification channel.
	ErrNotificationsDisabled = errors.New("notifications are not enabled for this listener")
	// ErrCredentialLocked means the shared failure budget has locked the credential.
	ErrCredentialLocked = errors.New("credential temporarily locked after authentication failures")
)

// CredentialCandidate is one listener credential row as the store sees it, reduced to the fields
// the authorization decision depends on.
type CredentialCandidate struct {
	// SecretHash is the encoded hash of the credential secret.
	SecretHash string
	// TenantID and ListenerID identify the listener the key authenticates.
	TenantID   string
	ListenerID string
	// ListenerType is ListenerTypeSubmission or ListenerTypeMTA.
	ListenerType string
	// NotificationsEnabled reports whether the listener's notification
	// integration is on. A key whose listener has it off is refused.
	NotificationsEnabled bool
}

// Store reads listener credential candidates. It is deliberately narrow: the authorization
// decision lives in this package so both the database-backed store and the test
// double exercise the same rules.
type Store interface {
	// ListListenerCredentialsByUsername returns every key row registered under a prefix.
	ListListenerCredentialsByUsername(ctx context.Context, prefix string) ([]CredentialCandidate, error)
}

// VerifierConfig bounds the verification cache. Both values are security
// parameters: the cache TTL is one of the two bounds on revocation latency.
type VerifierConfig struct {
	// CacheTTL is how long a successful verification may be reused. It must not
	// exceed the issued user-JWT lifetime.
	CacheTTL time.Duration
	// CacheEntries bounds the cache so a large key population cannot grow
	// process memory without limit.
	CacheEntries int
}

// Credential is one authentication attempt from a connecting client.
type Credential struct {
	// Prefix is the listener credential prefix the client presented as its username. It is
	// also the failure budget's identity: the credential is what is being guessed
	// at, and a client cannot present another tenant's prefix to lock them out.
	Prefix string
	// Secret is the listener credential secret the client presented as its password.
	Secret string
}

// cacheDigestKeySize is the length of the HMAC key that derives cache keys from secrets.
const cacheDigestKeySize = 32

// Verifier resolves a presented listener credential to exactly one listener grant.
type Verifier struct {
	store    Store
	lockouts Lockouts
	config   VerifierConfig
	verify   func(secret, encodedHash string) (bool, error)
	now      func() time.Time
	// cacheDigestKey keys the secret digest in each cache key. It is random,
	// drawn once by NewVerifier, held only in memory, and never logged.
	cacheDigestKey []byte

	mu    sync.Mutex
	cache map[string]cacheEntry
}

// cacheEntry is one cached successful verification.
type cacheEntry struct {
	grant     Grant
	expiresAt time.Time
}

// NewVerifier returns a verifier with the given store and optional shared
// budget. A nil budget disables lockout checks and is only for development.
func NewVerifier(store Store, lockouts Lockouts, config VerifierConfig) (*Verifier, error) {
	if store == nil {
		return nil, fmt.Errorf("nats auth callout: store is required")
	}
	if config.CacheTTL <= 0 {
		return nil, fmt.Errorf("nats auth callout: cache ttl must be positive")
	}
	if config.CacheEntries <= 0 {
		return nil, fmt.Errorf("nats auth callout: cache entries must be positive")
	}
	digestKey := make([]byte, cacheDigestKeySize)
	if _, err := rand.Read(digestKey); err != nil {
		return nil, fmt.Errorf("nats auth callout: generate cache digest key: %w", err)
	}
	return &Verifier{
		store:          store,
		lockouts:       lockouts,
		config:         config,
		verify:         credentials.Verify,
		now:            time.Now,
		cacheDigestKey: digestKey,
		cache:          make(map[string]cacheEntry),
	}, nil
}

// Verify resolves a credential to a grant. Every refusal is recorded against
// the shared failure budget for that listener credential prefix; a successful verification
// is cached for CacheTTL.
func (v *Verifier) Verify(ctx context.Context, cred Credential) (Grant, error) {
	prefix := strings.TrimSpace(cred.Prefix)
	if prefix == "" || cred.Secret == "" {
		return Grant{}, v.refuse(ctx, prefix, ErrInvalidCredentials)
	}

	if v.lockouts != nil {
		locked, err := v.lockouts.Locked(ctx, prefix)
		if err != nil {
			return Grant{}, fmt.Errorf("nats auth callout: check credential lock: %w", err)
		}
		if locked {
			return Grant{}, ErrCredentialLocked
		}
	}

	if grant, ok := v.cached(prefix, cred.Secret); ok {
		return grant, nil
	}

	candidates, err := v.store.ListListenerCredentialsByUsername(ctx, prefix)
	if err != nil {
		return Grant{}, fmt.Errorf("nats auth callout: list listener credentials for prefix: %w", err)
	}

	matched, matches, verifyErr := v.match(cred.Secret, candidates)

	switch {
	case matches == 0:
		if verifyErr != nil {
			return Grant{}, verifyErr
		}
		return Grant{}, v.refuse(ctx, prefix, ErrInvalidCredentials)
	case matches > 1:
		return Grant{}, v.refuse(ctx, prefix, ErrAmbiguousCredentials)
	case !matched.NotificationsEnabled:
		return Grant{}, v.refuse(ctx, prefix, ErrNotificationsDisabled)
	case matched.TenantID == "" || matched.ListenerID == "":
		return Grant{}, fmt.Errorf("nats auth callout: listener credential for listener %q has no tenant binding", matched.ListenerID)
	}

	grant := Grant{TenantID: matched.TenantID, ListenerID: matched.ListenerID}
	v.remember(prefix, cred.Secret, grant)
	return grant, nil
}

// match checks secret against every candidate's hash. It returns the last candidate that matched,
// how many did, and the first error a hash check returned.
func (v *Verifier) match(secret string, candidates []CredentialCandidate) (*CredentialCandidate, int, error) {
	var matched *CredentialCandidate
	matches := 0
	var verifyErr error
	for i := range candidates {
		ok, err := v.verify(secret, candidates[i].SecretHash)
		if err != nil {
			if verifyErr == nil {
				verifyErr = fmt.Errorf("nats auth callout: verify listener credential hash: %w", err)
			}
			continue
		}
		if ok {
			matches++
			matched = &candidates[i]
		}
	}
	return matched, matches, verifyErr
}

// refuse records a failed attempt against the shared budget for the credential
// and returns the refusal, so a caller cannot forget the accounting. A budget
// outage fails closed: the attempt is refused as an unavailable decision rather
// than being allowed.
func (v *Verifier) refuse(ctx context.Context, username string, reason error) error {
	if v.lockouts == nil {
		return reason
	}
	locked, err := v.lockouts.RecordFailure(ctx, username)
	if err != nil {
		return err
	}
	if locked {
		return ErrCredentialLocked
	}
	return reason
}

// cached returns a live cached grant for the credential.
func (v *Verifier) cached(prefix, secret string) (Grant, bool) {
	key := v.cacheKey(prefix, secret)
	now := v.now()

	v.mu.Lock()
	defer v.mu.Unlock()
	entry, ok := v.cache[key]
	if !ok {
		return Grant{}, false
	}
	if !now.Before(entry.expiresAt) {
		delete(v.cache, key)
		return Grant{}, false
	}
	return entry.grant, true
}

// remember caches a successful verification, evicting the nearest-expiring
// entry when the cache is full. Failures are never cached, so a revoked key
// cannot be admitted from a stale entry beyond CacheTTL.
func (v *Verifier) remember(prefix, secret string, grant Grant) {
	key := v.cacheKey(prefix, secret)
	expiresAt := v.now().Add(v.config.CacheTTL)

	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.cache) >= v.config.CacheEntries {
		var oldestKey string
		var oldest time.Time
		for candidate, entry := range v.cache {
			if oldestKey == "" || entry.expiresAt.Before(oldest) {
				oldestKey, oldest = candidate, entry.expiresAt
			}
		}
		delete(v.cache, oldestKey)
	}
	v.cache[key] = cacheEntry{grant: grant, expiresAt: expiresAt}
}

// cacheKey derives the cache key from the prefix and an HMAC-SHA256 of the
// secret under the verifier's digest key, so the secret itself is never held as
// a map key and a key read out of process memory cannot be brute-forced offline
// without the digest key. A verifier not built by NewVerifier has no digest key
// and panics here rather than fall back to an unkeyed digest.
func (v *Verifier) cacheKey(prefix, secret string) string {
	if len(v.cacheDigestKey) == 0 {
		panic("nats auth callout: verifier has no cache digest key; build it with NewVerifier")
	}
	mac := hmac.New(sha256.New, v.cacheDigestKey)
	mac.Write([]byte(secret))
	return prefix + "\x00" + hex.EncodeToString(mac.Sum(nil))
}
