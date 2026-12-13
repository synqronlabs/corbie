// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/valkey-io/valkey-go"
)

// The scripts touch all bucket keys in one atomic operation, so Valkey Cluster
// requires their keys to share a hash slot.
const defaultHashTag = "{rate-limit}"

var (
	// ErrLimited is returned when a rate-limit bucket has no tokens or no
	// concurrency slot available. Use errors.As with Error for retry detail.
	ErrLimited = errors.New("rate limit exceeded")
	// ErrReservationExpired is returned when a reservation is used after its
	// TTL lapsed and its budget was reclaimed.
	ErrReservationExpired = errors.New("rate limit reservation expired")
)

// Error describes which bucket limited a request and how long to wait.
// It wraps ErrLimited so errors.Is continues to match the sentinel.
type Error struct {
	Bucket     string
	RetryAfter time.Duration
}

// Error returns the rate-limit failure message, naming the limiting bucket when known.
func (e *Error) Error() string {
	if e == nil || e.Bucket == "" {
		return ErrLimited.Error()
	}
	return fmt.Sprintf("%s: %s", ErrLimited, e.Bucket)
}

// Unwrap returns ErrLimited so errors.Is matches the rate-limit sentinel.
func (e *Error) Unwrap() error {
	return ErrLimited
}

// Limiter reserves token and concurrency budget and reports backend health.
// Reservations must be released (or committed for pending variants) so
// budget does not leak.
type Limiter interface {
	Reserve(context.Context, []Bucket) (Reservation, error)
	Ping(context.Context) error
	Close()
}

// PendingLimiter supports token reservations that can be committed after a
// durable side effect or rolled back when that side effect fails.
type PendingLimiter interface {
	ReservePending(context.Context, []Bucket) (PendingReservation, error)
}

// PendingReservation commits consumed tokens after success or releases them so
// a failed operation can be retried without being throttled by its own attempt.
type PendingReservation interface {
	Commit(context.Context) error
	Release(context.Context) error
}

// Reservation holds consumed rate-limit budget. Release returns uncommitted
// budget; implementations must tolerate duplicate or post-commit release.
type Reservation interface {
	Release(context.Context) error
}

// RenewableReservation is a concurrency reservation whose expiry can be
// extended while the protected operation remains active.
type RenewableReservation interface {
	Reservation
	Renew(context.Context) error
}

// Bucket configures token and concurrency costs for one rate-limit key.
// TokenCost consumes burst tokens; ConcurrencyCost holds a slot until
// release. StateTTL optionally overrides bucket state retention.
type Bucket struct {
	Key             string
	RatePerMinute   float64
	Burst           int
	TokenCost       int
	MaxConcurrency  int
	ConcurrencyCost int
	// StateTTL overrides how long bucket state is retained when no request
	// touches it. Callers combining token and concurrency costs should normally
	// leave this unset so the limiter's reservation TTL remains authoritative.
	StateTTL time.Duration
}

// NoopReservation is a Reservation that does nothing. It is used when rate
// limiting is disabled so callers keep the same release/renew flow.
type NoopReservation struct{}

// Release is a no-op returning nil.
func (NoopReservation) Release(context.Context) error { return nil }

// Renew is a no-op returning nil.
func (NoopReservation) Renew(context.Context) error { return nil }

// MemoryLimiter is an in-process token-bucket and concurrency limiter. It is
// for single-instance use only; distributed enforcement needs ValkeyLimiter.
// The zero value is not usable, use NewMemoryLimiter.
type MemoryLimiter struct {
	mu     sync.Mutex
	ttl    time.Duration
	states map[string]*memoryState
	now    func() time.Time
}

type memoryState struct {
	tokens       float64
	updatedAt    time.Time
	reservations map[string]memoryReservationEntry
	lastSeen     time.Time
	stateTTL     time.Duration
}

type memoryReservation struct {
	limiter   *MemoryLimiter
	id        string
	costs     map[string]int
	tokens    map[string]memoryTokenRefund
	mu        sync.Mutex
	committed bool
	released  bool
}

type memoryTokenRefund struct {
	cost  int
	burst int
}

type memoryReservationEntry struct {
	cost      int
	expiresAt time.Time
}

// NewMemoryLimiter returns an in-process limiter with the given reservation
// TTL. Non-positive TTLs default to one minute.
func NewMemoryLimiter(ttl time.Duration) *MemoryLimiter {
	if ttl <= 0 {
		ttl = time.Minute
	}
	return &MemoryLimiter{
		ttl:    ttl,
		states: make(map[string]*memoryState),
		now:    time.Now,
	}
}

// Reserve consumes token and concurrency budget for buckets, returning a
// reservation or an Error with retry detail when limited.
func (l *MemoryLimiter) Reserve(_ context.Context, buckets []Bucket) (Reservation, error) {
	return l.reserve(buckets, false)
}

// ReservePending reserves token budget that must be committed after the
// durable side effect or released on failure. Concurrency costs are
// unsupported and rejected.
func (l *MemoryLimiter) ReservePending(_ context.Context, buckets []Bucket) (PendingReservation, error) {
	for _, bucket := range buckets {
		if bucket.ConcurrencyCost > 0 {
			return nil, fmt.Errorf("pending rate limit reservations do not support concurrency costs")
		}
	}
	reservation, err := l.reserve(buckets, true)
	if err != nil {
		return nil, err
	}
	memoryRes, ok := reservation.(*memoryReservation)
	if !ok {
		return nil, fmt.Errorf("pending memory reservation has unexpected type %T", reservation)
	}
	return memoryRes, nil
}

func (l *MemoryLimiter) reserve(buckets []Bucket, pending bool) (Reservation, error) {
	normalized := NormalizeBuckets(buckets)
	if len(normalized) == 0 {
		if pending {
			return &memoryReservation{committed: true}, nil
		}
		return NoopReservation{}, nil
	}

	now := l.now()
	reservationID, err := newReservationID()
	if err != nil {
		return nil, fmt.Errorf("generate rate limit reservation id: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)

	if denied := l.denial(normalized, now); denied != nil {
		return nil, denied
	}

	releaseCosts, tokenRefunds := l.take(normalized, now, reservationID, pending)

	if len(releaseCosts) == 0 && !pending {
		return NoopReservation{}, nil
	}
	return &memoryReservation{limiter: l, id: reservationID, costs: releaseCosts, tokens: tokenRefunds, committed: !pending}, nil
}

// Ping reports in-process limiter health and is always nil. It exists so
// MemoryLimiter satisfies the same health surface as distributed limiters.
func (l *MemoryLimiter) Ping(context.Context) error { return nil }

// Close releases in-process limiter resources. It is a no-op kept for
// interface symmetry with distributed limiters.
func (l *MemoryLimiter) Close() {}

func (l *MemoryLimiter) stateFor(bucket Bucket, now time.Time) *memoryState {
	state := l.states[bucket.Key]
	stateTTL := bucket.StateTTL
	if stateTTL <= 0 {
		stateTTL = l.ttl
	}
	if state == nil {
		state = &memoryState{
			tokens:       float64(bucket.Burst),
			updatedAt:    now,
			reservations: make(map[string]memoryReservationEntry),
			lastSeen:     now,
			stateTTL:     stateTTL,
		}
		l.states[bucket.Key] = state
	} else if stateTTL > state.stateTTL {
		state.stateTTL = stateTTL
	}
	return state
}

func (l *MemoryLimiter) prune(now time.Time) {
	for key, state := range l.states {
		for reservationID, reservation := range state.reservations {
			if !now.Before(reservation.expiresAt) {
				delete(state.reservations, reservationID)
			}
		}
		stateTTL := state.stateTTL
		if stateTTL <= 0 {
			stateTTL = l.ttl
		}
		if len(state.reservations) == 0 && now.Sub(state.lastSeen) > stateTTL {
			delete(l.states, key)
		}
	}
}

func memoryConcurrency(state *memoryState) int {
	concurrency := 0
	for _, reservation := range state.reservations {
		concurrency += reservation.cost
	}
	return concurrency
}

// Renew extends the in-memory reservation expiry while the protected operation remains active.
func (r *memoryReservation) Renew(context.Context) error {
	if r.limiter == nil || len(r.costs) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.released {
		return ErrReservationExpired
	}

	now := r.limiter.now()
	r.limiter.mu.Lock()
	defer r.limiter.mu.Unlock()
	r.limiter.prune(now)
	for key := range r.costs {
		state := r.limiter.states[key]
		if state == nil {
			return ErrReservationExpired
		}
		if _, ok := state.reservations[r.id]; !ok {
			return ErrReservationExpired
		}
	}
	for key := range r.costs {
		state := r.limiter.states[key]
		reservation := state.reservations[r.id]
		reservation.expiresAt = now.Add(r.limiter.ttl)
		state.reservations[r.id] = reservation
		state.lastSeen = now
	}
	return nil
}

// Release returns uncommitted in-memory budget and frees concurrency slots.
func (r *memoryReservation) Release(context.Context) error {
	if r == nil || r.limiter == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.released {
		return nil
	}
	r.released = true

	now := r.limiter.now()
	r.limiter.mu.Lock()
	defer r.limiter.mu.Unlock()
	if !r.committed {
		for key, refund := range r.tokens {
			state := r.limiter.states[key]
			if state == nil {
				continue
			}
			state.tokens = math.Min(float64(refund.burst), state.tokens+float64(refund.cost))
			state.lastSeen = now
		}
	}
	for key := range r.costs {
		state := r.limiter.states[key]
		if state == nil {
			continue
		}
		delete(state.reservations, r.id)
		state.lastSeen = now
	}
	return nil
}

// Commit marks in-memory tokens as consumed and releases concurrency slots without refunding tokens.
func (r *memoryReservation) Commit(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	if r.released {
		r.mu.Unlock()
		return ErrReservationExpired
	}
	r.committed = true
	r.mu.Unlock()
	return r.Release(ctx)
}

func refillTokens(state *memoryState, bucket Bucket, now time.Time) float64 {
	if state == nil {
		return float64(bucket.Burst)
	}
	tokens := state.tokens
	if bucket.RatePerMinute > 0 {
		elapsed := now.Sub(state.updatedAt)
		if elapsed > 0 {
			tokens += elapsed.Minutes() * bucket.RatePerMinute
		}
	}
	return math.Min(float64(bucket.Burst), tokens)
}

func tokenWait(bucket Bucket, deficit float64) time.Duration {
	if bucket.RatePerMinute <= 0 {
		return time.Second
	}
	wait := time.Duration(math.Ceil(deficit/bucket.RatePerMinute*float64(time.Minute))) * time.Nanosecond
	if wait < time.Millisecond {
		return time.Millisecond
	}
	return wait
}

// ValkeyOptions configures the distributed Valkey-backed limiter: addresses
// and auth, key namespacing, reservation TTL, and optional TLS. Empty
// optionals take safe development defaults.
type ValkeyOptions struct {
	Addresses         []string
	Username          string
	Password          string
	DB                int
	KeyPrefix         string
	HashTag           string
	ClientName        string
	ConnectTimeout    time.Duration
	ReservationTTL    time.Duration
	ForceSingleClient bool
	// TLSCAFile names the CA that signs the Valkey server certificate. Empty
	// leaves the connection plaintext for the development and staging listeners.
	TLSCAFile string
	// TLSServerName overrides the verified name when it differs from the dialed
	// address.
	TLSServerName string
}

// ValkeyLimiter enforces token-bucket and concurrency limits across
// instances via atomic Valkey scripts. Use NewValkeyLimiter to construct.
type ValkeyLimiter struct {
	client         valkey.Client
	prefix         string
	hashTag        string
	ttlMillis      int64
	reserveScript  *valkey.Lua
	renewScript    *valkey.Lua
	releaseScript  *valkey.Lua
	rollbackScript *valkey.Lua
}

type valkeyReservation struct {
	limiter      *ValkeyLimiter
	id           string
	keys         []string
	tokenKeys    []string
	rollbackArgs []string
	mu           sync.Mutex
	committed    bool
	released     bool
}

// NewValkeyLimiter connects to Valkey, applies defaults, and verifies
// connectivity before returning the limiter. The caller owns Close.
func NewValkeyLimiter(ctx context.Context, opts ValkeyOptions) (*ValkeyLimiter, error) {
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = 5 * time.Second
	}
	if opts.ReservationTTL <= 0 {
		opts.ReservationTTL = 5 * time.Minute
	}
	if strings.TrimSpace(opts.HashTag) == "" {
		opts.HashTag = defaultHashTag
	}
	if strings.TrimSpace(opts.ClientName) == "" {
		opts.ClientName = "corbie-rate-limit"
	}

	dialer := net.Dialer{Timeout: opts.ConnectTimeout}
	tlsCfg, err := ValkeyTLSConfig(opts.TLSCAFile, opts.TLSServerName)
	if err != nil {
		return nil, fmt.Errorf("rate limit valkey tls: %w", err)
	}
	client, err := valkey.NewClient(valkey.ClientOption{
		InitAddress:       opts.Addresses,
		Username:          strings.TrimSpace(opts.Username),
		Password:          opts.Password,
		SelectDB:          opts.DB,
		ClientName:        strings.TrimSpace(opts.ClientName),
		Dialer:            dialer,
		DisableCache:      true,
		ForceSingleClient: opts.ForceSingleClient,
		TLSConfig:         tlsCfg,
	})
	if err != nil {
		return nil, fmt.Errorf("rate limit valkey client: %w", err)
	}

	limiter := &ValkeyLimiter{
		client:         client,
		prefix:         strings.Trim(strings.TrimSpace(opts.KeyPrefix), ":"),
		hashTag:        strings.TrimSpace(opts.HashTag),
		ttlMillis:      int64(opts.ReservationTTL / time.Millisecond),
		reserveScript:  valkey.NewLuaScript(valkeyReserveScript),
		renewScript:    valkey.NewLuaScript(valkeyRenewScript),
		releaseScript:  valkey.NewLuaScript(valkeyReleaseScript),
		rollbackScript: valkey.NewLuaScript(valkeyRollbackScript),
	}
	if limiter.ttlMillis <= 0 {
		limiter.ttlMillis = int64((5 * time.Minute) / time.Millisecond)
	}
	if err := limiter.Ping(ctx); err != nil {
		client.Close()
		return nil, err
	}
	return limiter, nil
}

// Reserve consumes distributed token and concurrency budget, returning a
// reservation or an Error with retry detail when limited.
func (l *ValkeyLimiter) Reserve(ctx context.Context, buckets []Bucket) (Reservation, error) {
	return l.reserve(ctx, buckets, false)
}

// ReservePending reserves distributed token budget committable after the
// durable side effect. Concurrency costs are unsupported and rejected.
func (l *ValkeyLimiter) ReservePending(ctx context.Context, buckets []Bucket) (PendingReservation, error) {
	for _, bucket := range buckets {
		if bucket.ConcurrencyCost > 0 {
			return nil, fmt.Errorf("pending rate limit reservations do not support concurrency costs")
		}
	}
	reservation, err := l.reserve(ctx, buckets, true)
	if err != nil {
		return nil, err
	}
	valkeyRes, ok := reservation.(*valkeyReservation)
	if !ok {
		return nil, fmt.Errorf("pending valkey reservation has unexpected type %T", reservation)
	}
	return valkeyRes, nil
}

// denial is the error for the bucket that must wait longest, or nil when every bucket has the
// tokens and concurrency the reservation needs. The caller holds l.mu.
func (l *MemoryLimiter) denial(normalized []Bucket, now time.Time) *Error {
	var deniedBucket string
	var retryAfter time.Duration
	deny := func(bucket string, wait time.Duration) {
		if retryAfter == 0 || wait > retryAfter {
			retryAfter, deniedBucket = wait, bucket
		}
	}
	for _, bucket := range normalized {
		state := l.stateFor(bucket, now)
		tokens := refillTokens(state, bucket, now)
		if bucket.TokenCost > 0 && tokens < float64(bucket.TokenCost) {
			deny(bucket.Key, tokenWait(bucket, float64(bucket.TokenCost)-tokens))
		}
		if bucket.ConcurrencyCost > 0 && bucket.MaxConcurrency > 0 && memoryConcurrency(state)+bucket.ConcurrencyCost > bucket.MaxConcurrency {
			deny(bucket.Key, time.Second)
		}
	}
	if retryAfter == 0 {
		return nil
	}
	return &Error{Bucket: deniedBucket, RetryAfter: retryAfter}
}

// take spends each bucket's tokens and records the reservation's concurrency, returning what a
// release gives back and, for a pending reservation, what a rollback refunds. The caller holds
// l.mu.
func (l *MemoryLimiter) take(normalized []Bucket, now time.Time, reservationID string, pending bool) (map[string]int, map[string]memoryTokenRefund) {
	releaseCosts := make(map[string]int)
	tokenRefunds := make(map[string]memoryTokenRefund)
	for _, bucket := range normalized {
		state := l.stateFor(bucket, now)
		state.tokens = refillTokens(state, bucket, now)
		if bucket.TokenCost > 0 {
			state.tokens -= float64(bucket.TokenCost)
			if pending {
				tokenRefunds[bucket.Key] = memoryTokenRefund{cost: bucket.TokenCost, burst: bucket.Burst}
			}
		}
		state.updatedAt = now
		state.lastSeen = now
		if bucket.ConcurrencyCost > 0 {
			state.reservations[reservationID] = memoryReservationEntry{
				cost:      bucket.ConcurrencyCost,
				expiresAt: now.Add(l.ttl),
			}
			releaseCosts[bucket.Key] += bucket.ConcurrencyCost
		}
	}
	return releaseCosts, tokenRefunds
}

func (l *ValkeyLimiter) reserve(ctx context.Context, buckets []Bucket, pending bool) (Reservation, error) {
	normalized := NormalizeBuckets(buckets)
	if len(normalized) == 0 {
		if pending {
			return &valkeyReservation{committed: true}, nil
		}
		return NoopReservation{}, nil
	}

	reservationID, err := newReservationID()
	if err != nil {
		return nil, fmt.Errorf("generate rate limit reservation id: %w", err)
	}
	call := l.reserveCall(normalized, reservationID, pending)
	values, err := l.reserveScript.Exec(ctx, l.client, call.keys, call.args).AsStrSlice()
	if err != nil {
		return nil, fmt.Errorf("rate limit reserve: %w", err)
	}
	if len(values) < 2 || values[0] != "1" {
		return nil, reserveDenied(values)
	}
	if len(call.releaseKeys) == 0 && !pending {
		return NoopReservation{}, nil
	}
	return &valkeyReservation{
		limiter: l, id: reservationID, keys: call.releaseKeys, tokenKeys: call.tokenKeys,
		rollbackArgs: call.rollbackArgs, committed: !pending,
	}, nil
}

// valkeyReserveCall is the reserve script's keys and arguments, and the keys and arguments its
// release and rollback need afterwards.
type valkeyReserveCall struct {
	keys, args                           []string
	releaseKeys, tokenKeys, rollbackArgs []string
}

// reserveCall lays out the reserve script's input: three keys per bucket, and its count, the
// reservation ID, and six arguments per bucket.
func (l *ValkeyLimiter) reserveCall(normalized []Bucket, reservationID string, pending bool) valkeyReserveCall {
	call := valkeyReserveCall{
		keys:         make([]string, 0, len(normalized)*3),
		args:         make([]string, 0, 2+len(normalized)*6),
		releaseKeys:  make([]string, 0, len(normalized)*2),
		tokenKeys:    make([]string, 0, len(normalized)),
		rollbackArgs: make([]string, 0, len(normalized)*2),
	}
	call.args = append(call.args, fmt.Sprintf("%d", len(normalized)), reservationID)
	for _, bucket := range normalized {
		key := l.key(bucket.Key)
		reservationKey := key + ":reservations"
		expiryKey := key + ":reservation-expiry"
		call.keys = append(call.keys, key, reservationKey, expiryKey)
		call.args = append(call.args,
			formatRatePerMillisecond(bucket.RatePerMinute),
			fmt.Sprintf("%d", bucket.Burst),
			fmt.Sprintf("%d", bucket.TokenCost),
			fmt.Sprintf("%d", bucket.MaxConcurrency),
			fmt.Sprintf("%d", bucket.ConcurrencyCost),
			fmt.Sprintf("%d", l.stateTTLMillis(bucket)),
		)
		if bucket.ConcurrencyCost > 0 {
			call.releaseKeys = append(call.releaseKeys, reservationKey, expiryKey)
		}
		if pending && bucket.TokenCost > 0 {
			call.tokenKeys = append(call.tokenKeys, key)
			call.rollbackArgs = append(call.rollbackArgs, fmt.Sprintf("%d", bucket.TokenCost), fmt.Sprintf("%d", bucket.Burst))
		}
	}
	return call
}

// stateTTLMillis is how long the bucket's state lives, in at least one millisecond: its own TTL, or
// the limiter's.
func (l *ValkeyLimiter) stateTTLMillis(bucket Bucket) int64 {
	if bucket.StateTTL <= 0 {
		return l.ttlMillis
	}
	return max(int64(bucket.StateTTL/time.Millisecond), 1)
}

// reserveDenied reads the script's refusal: the retry delay in milliseconds (a second when absent)
// and the bucket that refused.
func reserveDenied(values []string) *Error {
	retryAfter := time.Second
	if len(values) >= 2 {
		if millis, err := parsePositiveInt64(values[1]); err == nil && millis > 0 {
			retryAfter = time.Duration(millis) * time.Millisecond
		}
	}
	bucket := ""
	if len(values) >= 3 {
		bucket = values[2]
	}
	return &Error{Bucket: bucket, RetryAfter: retryAfter}
}

// Ping verifies Valkey connectivity for readiness reporting.
func (l *ValkeyLimiter) Ping(ctx context.Context) error {
	if l == nil || l.client == nil {
		return fmt.Errorf("rate limit valkey client is nil")
	}
	return l.client.Do(ctx, l.client.B().Ping().Build()).Error()
}

// Close releases the underlying Valkey client resources.
func (l *ValkeyLimiter) Close() {
	if l != nil && l.client != nil {
		l.client.Close()
	}
}

func (l *ValkeyLimiter) key(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "unknown"
	}
	raw = strings.NewReplacer(" ", "_", "\n", "_", "\r", "_", "\t", "_").Replace(raw)
	if l.prefix == "" {
		return l.hashTag + ":" + raw
	}
	return l.prefix + ":" + l.hashTag + ":" + raw
}

// Renew extends the Valkey-backed reservation expiry while the protected operation remains active.
func (r *valkeyReservation) Renew(ctx context.Context) error {
	if r == nil || r.limiter == nil || len(r.keys) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.released {
		return ErrReservationExpired
	}
	values, err := r.limiter.renewScript.Exec(ctx, r.limiter.client, r.keys, []string{
		fmt.Sprintf("%d", len(r.keys)/2),
		r.id,
		fmt.Sprintf("%d", r.limiter.ttlMillis),
	}).AsStrSlice()
	if err != nil {
		return fmt.Errorf("rate limit reservation renew: %w", err)
	}
	if len(values) == 0 || values[0] != "1" {
		return ErrReservationExpired
	}
	return nil
}

// Release returns uncommitted Valkey budget and frees concurrency slots.
func (r *valkeyReservation) Release(ctx context.Context) error {
	if r == nil || r.limiter == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.released {
		return nil
	}
	if !r.committed && len(r.tokenKeys) > 0 {
		args := append([]string{fmt.Sprintf("%d", len(r.tokenKeys))}, r.rollbackArgs...)
		if err := r.limiter.rollbackScript.Exec(ctx, r.limiter.client, r.tokenKeys, args).Error(); err != nil {
			return fmt.Errorf("rate limit token rollback: %w", err)
		}
	}
	if len(r.keys) > 0 {
		if err := r.limiter.releaseScript.Exec(ctx, r.limiter.client, r.keys, []string{r.id}).Error(); err != nil {
			return fmt.Errorf("rate limit release: %w", err)
		}
	}
	r.released = true
	return nil
}

// Commit marks Valkey-backed tokens as consumed and releases concurrency slots without refunding tokens.
func (r *valkeyReservation) Commit(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	if r.released {
		r.mu.Unlock()
		return ErrReservationExpired
	}
	r.committed = true
	r.mu.Unlock()
	return r.Release(ctx)
}

// The rollback script restores only token costs. Pending reservations reject
// concurrency buckets, so no lease state needs to be restored here.
const valkeyRollbackScript = `
local count = tonumber(ARGV[1])
for i = 1, count do
  local base = 2 + ((i - 1) * 2)
  local cost = tonumber(ARGV[base])
  local burst = tonumber(ARGV[base + 1])
  local tokens = tonumber(redis.call('HGET', KEYS[i], 'tokens'))
  if tokens ~= nil then
    redis.call('HSET', KEYS[i], 'tokens', tostring(math.min(burst, tokens + cost)))
  end
end
return {'1'}
`

func newReservationID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func parsePositiveInt64(value string) (int64, error) {
	var parsed int64
	_, err := fmt.Sscanf(value, "%d", &parsed)
	return parsed, err
}

func formatRatePerMillisecond(ratePerMinute float64) string {
	return strconv.FormatFloat(ratePerMinute/60000.0, 'g', -1, 64)
}

// NormalizeBuckets merges duplicate bucket keys by summing costs and taking
// the strictest rates, dropping empty keys. A nil/empty input yields nil.
func NormalizeBuckets(buckets []Bucket) []Bucket {
	if len(buckets) == 0 {
		return nil
	}
	merged := make(map[string]Bucket, len(buckets))
	for _, bucket := range buckets {
		bucket.Key = strings.TrimSpace(bucket.Key)
		if bucket.Key == "" || (bucket.TokenCost <= 0 && bucket.ConcurrencyCost <= 0) {
			continue
		}
		if bucket.Burst <= 0 {
			bucket.Burst = 1
		}
		if existing, ok := merged[bucket.Key]; ok {
			bucket = mergeBuckets(existing, bucket)
		}
		merged[bucket.Key] = bucket
	}
	normalized := make([]Bucket, 0, len(merged))
	for _, bucket := range merged {
		normalized = append(normalized, bucket)
	}
	return normalized
}

// mergeBuckets combines two buckets with one key: the costs add up, and each limit takes the
// stricter value, where zero means unset. Burst and state TTL take the larger.
func mergeBuckets(existing, bucket Bucket) Bucket {
	existing.TokenCost += bucket.TokenCost
	existing.ConcurrencyCost += bucket.ConcurrencyCost
	existing.RatePerMinute = stricterLimit(existing.RatePerMinute, bucket.RatePerMinute)
	existing.MaxConcurrency = stricterLimit(existing.MaxConcurrency, bucket.MaxConcurrency)
	existing.Burst = max(existing.Burst, bucket.Burst)
	existing.StateTTL = max(existing.StateTTL, bucket.StateTTL)
	return existing
}

// stricterLimit is the smaller of two positive limits, ignoring an unset (non-positive) one.
func stricterLimit[T int | float64](existing, next T) T {
	if next > 0 && (existing == 0 || next < existing) {
		return next
	}
	return existing
}

const valkeyReserveScript = `
local count = tonumber(ARGV[1])
local reservation_id = ARGV[2]
local now = redis.call('TIME')
local now_ms = tonumber(now[1]) * 1000 + math.floor(tonumber(now[2]) / 1000)
local max_wait = 0
local denied = ''

for i = 1, count do
  local base = 3 + ((i - 1) * 6)
  local key_base = 1 + ((i - 1) * 3)
  local rate_per_ms = tonumber(ARGV[base])
  local burst = tonumber(ARGV[base + 1])
  local token_cost = tonumber(ARGV[base + 2])
  local max_concurrency = tonumber(ARGV[base + 3])
  local concurrency_cost = tonumber(ARGV[base + 4])
  local ttl_ms = tonumber(ARGV[base + 5])
  local expired = redis.call('ZRANGEBYSCORE', KEYS[key_base + 2], '-inf', now_ms)
  for _, expired_id in ipairs(expired) do
    redis.call('HDEL', KEYS[key_base + 1], expired_id)
  end
  redis.call('ZREMRANGEBYSCORE', KEYS[key_base + 2], '-inf', now_ms)
  local values = redis.call('HMGET', KEYS[key_base], 'tokens', 'updated_ms')
  local tokens = tonumber(values[1])
  local updated_ms = tonumber(values[2])
  if tokens == nil then tokens = burst end
  if updated_ms == nil then updated_ms = now_ms end
  local concurrency = 0
  for _, cost in ipairs(redis.call('HVALS', KEYS[key_base + 1])) do
    concurrency = concurrency + tonumber(cost)
  end
  local elapsed = now_ms - updated_ms
  if elapsed < 0 then elapsed = 0 end
  tokens = math.min(burst, tokens + (elapsed * rate_per_ms))

  if token_cost > 0 and tokens < token_cost then
    local wait = ttl_ms
    if rate_per_ms > 0 then
      wait = math.ceil((token_cost - tokens) / rate_per_ms)
    end
    if wait > max_wait then
      max_wait = wait
      denied = KEYS[key_base]
    end
  end
  if concurrency_cost > 0 and max_concurrency > 0 and concurrency + concurrency_cost > max_concurrency then
    local wait = 1000
    if wait > max_wait then
      max_wait = wait
      denied = KEYS[key_base]
    end
  end
end

if max_wait > 0 then
  return {'0', tostring(max_wait), denied}
end

for i = 1, count do
  local base = 3 + ((i - 1) * 6)
  local key_base = 1 + ((i - 1) * 3)
  local rate_per_ms = tonumber(ARGV[base])
  local burst = tonumber(ARGV[base + 1])
  local token_cost = tonumber(ARGV[base + 2])
  local concurrency_cost = tonumber(ARGV[base + 4])
  local ttl_ms = tonumber(ARGV[base + 5])
  local values = redis.call('HMGET', KEYS[key_base], 'tokens', 'updated_ms')
  local tokens = tonumber(values[1])
  local updated_ms = tonumber(values[2])
  if tokens == nil then tokens = burst end
  if updated_ms == nil then updated_ms = now_ms end
  local elapsed = now_ms - updated_ms
  if elapsed < 0 then elapsed = 0 end
  tokens = math.min(burst, tokens + (elapsed * rate_per_ms))
  if token_cost > 0 then
    tokens = tokens - token_cost
  end
  if concurrency_cost > 0 then
    redis.call('HSET', KEYS[key_base + 1], reservation_id, tostring(concurrency_cost))
    redis.call('ZADD', KEYS[key_base + 2], now_ms + ttl_ms, reservation_id)
    redis.call('PEXPIRE', KEYS[key_base + 1], ttl_ms * 2)
    redis.call('PEXPIRE', KEYS[key_base + 2], ttl_ms * 2)
  end
  redis.call('HSET', KEYS[key_base], 'tokens', tostring(tokens), 'updated_ms', tostring(now_ms))
  redis.call('PEXPIRE', KEYS[key_base], ttl_ms)
end

return {'1', '0', ''}
`

const valkeyRenewScript = `
local count = tonumber(ARGV[1])
local reservation_id = ARGV[2]
local ttl_ms = tonumber(ARGV[3])
local now = redis.call('TIME')
local now_ms = tonumber(now[1]) * 1000 + math.floor(tonumber(now[2]) / 1000)

for i = 1, count do
  local key_base = 1 + ((i - 1) * 2)
  local expired = redis.call('ZRANGEBYSCORE', KEYS[key_base + 1], '-inf', now_ms)
  for _, expired_id in ipairs(expired) do
    redis.call('HDEL', KEYS[key_base], expired_id)
  end
  redis.call('ZREMRANGEBYSCORE', KEYS[key_base + 1], '-inf', now_ms)
  if redis.call('HEXISTS', KEYS[key_base], reservation_id) == 0 then
    return {'0'}
  end
end

for i = 1, count do
  local key_base = 1 + ((i - 1) * 2)
  redis.call('ZADD', KEYS[key_base + 1], now_ms + ttl_ms, reservation_id)
  redis.call('PEXPIRE', KEYS[key_base], ttl_ms * 2)
  redis.call('PEXPIRE', KEYS[key_base + 1], ttl_ms * 2)
end
return {'1'}
`

const valkeyReleaseScript = `
local reservation_id = ARGV[1]
for i = 1, #KEYS, 2 do
  redis.call('HDEL', KEYS[i], reservation_id)
  redis.call('ZREM', KEYS[i + 1], reservation_id)
end
return {'1'}
`
