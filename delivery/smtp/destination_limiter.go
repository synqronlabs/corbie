// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"corbie.sh/config"
	"corbie.sh/delivery"
)

const destinationFallbackCooldown = time.Minute

// DestinationLimiter throttles delivery per source IP, domain, and host with
// token buckets, concurrency caps, cooldowns, and adaptive degradation. Use
// NewDestinationLimiter to construct.
type DestinationLimiter struct {
	mu      sync.Mutex
	cfg     config.SMTPEgressThrottle
	buckets map[string]*destinationBucket
}

type destinationBucket struct {
	tokens                float64
	lastRefill            time.Time
	inFlight              int
	cooldownUntil         time.Time
	adaptiveEvents        []destinationAdaptiveEvent
	adaptiveLevel         int
	lastAdaptiveFailure   time.Time
	lastAdaptiveLevelMove time.Time
}

type destinationAdaptiveEvent struct {
	at      time.Time
	failure bool
	strong  bool
}

// DestinationReservation holds acquired per-destination budget until
// released. A zero reservation (nil limiter or no keys) is safe to release
// or apply results to as a no-op.
type DestinationReservation struct {
	limiter *DestinationLimiter
	keys    []string
}

// NewDestinationLimiter returns a limiter applying normalized throttle
// config, filling unset fields with safe defaults.
func NewDestinationLimiter(cfg config.SMTPEgressThrottle) *DestinationLimiter {
	cfg = normalizeDestinationThrottle(cfg)
	return &DestinationLimiter{
		cfg:     cfg,
		buckets: make(map[string]*destinationBucket),
	}
}

func normalizeDestinationThrottle(cfg config.SMTPEgressThrottle) config.SMTPEgressThrottle {
	if cfg.RatePerSecond <= 0 {
		cfg.RatePerSecond = 1
	}
	if cfg.Burst <= 0 {
		cfg.Burst = 1
	}
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = 1
	}
	if cfg.Adaptive.Enabled {
		if cfg.Adaptive.WindowSeconds <= 0 {
			cfg.Adaptive.WindowSeconds = config.DefaultSMTPEgressAdaptiveWindow
		}
		if cfg.Adaptive.MinSamples <= 0 {
			cfg.Adaptive.MinSamples = config.DefaultSMTPEgressAdaptiveMinSamples
		}
		if cfg.Adaptive.MinRateMultiplier <= 0 {
			cfg.Adaptive.MinRateMultiplier = config.DefaultSMTPEgressAdaptiveMinRate
		}
		if cfg.Adaptive.MinRateMultiplier > 1 {
			cfg.Adaptive.MinRateMultiplier = 1
		}
		if cfg.Adaptive.RecoverySeconds <= 0 {
			cfg.Adaptive.RecoverySeconds = config.DefaultSMTPEgressAdaptiveRecovery
		}
	}
	return cfg
}

// Reserve acquires per-destination budget for a delivery, returning a
// reservation or the wait before retrying. A nil limiter yields an empty
// reservation with no wait.
func (l *DestinationLimiter) Reserve(sourceIP, domain, host string, now time.Time) (DestinationReservation, time.Duration) {
	if l == nil {
		return DestinationReservation{}, 0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	keys := destinationThrottleKeys(sourceIP, domain, host)
	if len(keys) == 0 {
		return DestinationReservation{}, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	var wait time.Duration
	buckets := make([]*destinationBucket, 0, len(keys))
	for _, key := range keys {
		bucket := l.bucket(key, now)
		bucket.updateAdaptiveState(l.cfg, now)
		bucket.refill(l.cfg, now)
		buckets = append(buckets, bucket)
		if bucket.cooldownUntil.After(now) {
			wait = delivery.MaxDuration(wait, bucket.cooldownUntil.Sub(now))
		}
		if bucket.inFlight >= bucket.effectiveConcurrency(l.cfg) {
			wait = delivery.MaxDuration(wait, time.Second)
		}
		if bucket.tokens < 1 {
			wait = delivery.MaxDuration(wait, destinationTokenWait(bucket.effectiveRatePerSecond(l.cfg), bucket.tokens))
		}
	}
	if wait > 0 {
		return DestinationReservation{}, wait
	}
	for _, bucket := range buckets {
		bucket.tokens--
		bucket.inFlight++
	}
	return DestinationReservation{limiter: l, keys: keys}, 0
}

// Release returns the reservation's in-flight slots without recording an
// outcome. A zero reservation is a no-op.
func (r DestinationReservation) Release() {
	if r.limiter == nil || len(r.keys) == 0 {
		return
	}
	r.limiter.release(r.keys)
}

func (l *DestinationLimiter) release(keys []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, key := range keys {
		bucket := l.buckets[key]
		if bucket != nil && bucket.inFlight > 0 {
			bucket.inFlight--
		}
	}
}

// ApplyResult records a delivery outcome into adaptive state, returning any
// cooldown before the destination may be retried. A nil limiter returns zero.
func (l *DestinationLimiter) ApplyResult(sourceIP, domain, host string, result DeliveryResult, now time.Time) time.Duration {
	if l == nil {
		return 0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if result.Status == DeliveryStatusDelivered {
		l.recordAdaptiveResult(destinationThrottleKeys(sourceIP, domain, host), false, false, now)
		return 0
	}
	if result.Status != DeliveryStatusDeferred {
		return 0
	}

	cooldown := FailureBackoff(result)
	if cooldown <= 0 {
		cooldown = destinationFallbackCooldown
	}
	cooldownKeys := destinationCooldownKeys(sourceIP, domain, host, result)
	adaptiveKeys, strong := destinationAdaptiveFailureKeys(sourceIP, domain, host, result)
	if len(cooldownKeys) == 0 && len(adaptiveKeys) == 0 {
		return cooldown
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recordAdaptiveResultLocked(adaptiveKeys, true, strong, now)
	until := now.Add(cooldown)
	for _, key := range cooldownKeys {
		bucket := l.bucket(key, now)
		if until.After(bucket.cooldownUntil) {
			bucket.cooldownUntil = until
		}
	}
	return cooldown
}

func (l *DestinationLimiter) recordAdaptiveResult(keys []string, failure, strong bool, now time.Time) {
	if len(keys) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recordAdaptiveResultLocked(keys, failure, strong, now)
}

func (l *DestinationLimiter) recordAdaptiveResultLocked(keys []string, failure, strong bool, now time.Time) {
	if !l.cfg.Adaptive.Enabled {
		return
	}
	for _, key := range keys {
		bucket := l.bucket(key, now)
		bucket.recordAdaptiveResult(l.cfg, failure, strong, now)
	}
}

func (l *DestinationLimiter) bucket(key string, now time.Time) *destinationBucket {
	bucket := l.buckets[key]
	if bucket != nil {
		return bucket
	}
	bucket = &destinationBucket{
		tokens:     float64(l.cfg.Burst),
		lastRefill: now,
	}
	l.buckets[key] = bucket
	return bucket
}

func (b *destinationBucket) refill(cfg config.SMTPEgressThrottle, now time.Time) {
	if b.lastRefill.IsZero() {
		b.lastRefill = now
	}
	if now.After(b.lastRefill) {
		b.tokens += now.Sub(b.lastRefill).Seconds() * b.effectiveRatePerSecond(cfg)
		b.lastRefill = now
	}
	capacity := float64(b.effectiveBurst(cfg))
	if b.tokens > capacity {
		b.tokens = capacity
	}
}

func destinationTokenWait(ratePerSecond float64, tokens float64) time.Duration {
	if ratePerSecond <= 0 {
		return time.Minute
	}
	needed := 1 - tokens
	if needed <= 0 {
		return 0
	}
	wait := time.Duration(needed / ratePerSecond * float64(time.Second))
	if wait < time.Second {
		return time.Second
	}
	return wait
}

func (b *destinationBucket) effectiveRatePerSecond(cfg config.SMTPEgressThrottle) float64 {
	return cfg.RatePerSecond * b.adaptiveMultiplier(cfg)
}

func (b *destinationBucket) effectiveConcurrency(cfg config.SMTPEgressThrottle) int {
	concurrency := int(math.Floor(float64(cfg.MaxConcurrency) * b.adaptiveMultiplier(cfg)))
	if concurrency < 1 {
		return 1
	}
	return concurrency
}

func (b *destinationBucket) effectiveBurst(cfg config.SMTPEgressThrottle) int {
	burst := int(math.Floor(float64(cfg.Burst) * b.adaptiveMultiplier(cfg)))
	if burst < 1 {
		return 1
	}
	return burst
}

func (b *destinationBucket) adaptiveMultiplier(cfg config.SMTPEgressThrottle) float64 {
	if !cfg.Adaptive.Enabled {
		return 1
	}
	switch b.adaptiveLevel {
	case 0:
		return 1
	case 1:
		return 0.75
	case 2:
		return 0.50
	case 3:
		return 0.25
	default:
		return cfg.Adaptive.MinRateMultiplier
	}
}

func (b *destinationBucket) recordAdaptiveResult(cfg config.SMTPEgressThrottle, failure, strong bool, now time.Time) {
	if !cfg.Adaptive.Enabled {
		return
	}
	b.pruneAdaptiveEvents(cfg, now)
	b.adaptiveEvents = append(b.adaptiveEvents, destinationAdaptiveEvent{
		at:      now,
		failure: failure,
		strong:  strong,
	})
	if failure {
		b.lastAdaptiveFailure = now
	}
	b.updateAdaptiveState(cfg, now)
}

func (b *destinationBucket) updateAdaptiveState(cfg config.SMTPEgressThrottle, now time.Time) {
	if !cfg.Adaptive.Enabled {
		return
	}
	b.pruneAdaptiveEvents(cfg, now)
	target := b.adaptiveTargetLevel(cfg)
	if target > b.adaptiveLevel {
		b.adaptiveLevel = target
		b.lastAdaptiveLevelMove = now
		b.capAdaptiveTokens(cfg)
		return
	}
	if target < b.adaptiveLevel && b.canRecoverAdaptiveLevel(cfg, now) {
		b.adaptiveLevel--
		b.lastAdaptiveLevelMove = now
		b.capAdaptiveTokens(cfg)
	}
}

func (b *destinationBucket) pruneAdaptiveEvents(cfg config.SMTPEgressThrottle, now time.Time) {
	if len(b.adaptiveEvents) == 0 {
		return
	}
	cutoff := now.Add(-time.Duration(cfg.Adaptive.WindowSeconds) * time.Second)
	first := 0
	for first < len(b.adaptiveEvents) && b.adaptiveEvents[first].at.Before(cutoff) {
		first++
	}
	if first == 0 {
		return
	}
	copy(b.adaptiveEvents, b.adaptiveEvents[first:])
	b.adaptiveEvents = b.adaptiveEvents[:len(b.adaptiveEvents)-first]
}

func (b *destinationBucket) adaptiveTargetLevel(cfg config.SMTPEgressThrottle) int {
	if b.consecutiveStrongAdaptiveFailures() >= 3 {
		return 4
	}
	if len(b.adaptiveEvents) < cfg.Adaptive.MinSamples {
		return 0
	}
	failures := 0
	for _, event := range b.adaptiveEvents {
		if event.failure {
			failures++
		}
	}
	ratio := float64(failures) / float64(len(b.adaptiveEvents))
	switch {
	case ratio >= 0.70:
		return 4
	case ratio >= 0.50:
		return 3
	case ratio >= 0.35:
		return 2
	case ratio >= 0.20:
		return 1
	default:
		return 0
	}
}

func (b *destinationBucket) consecutiveStrongAdaptiveFailures() int {
	count := 0
	for _, event := range slices.Backward(b.adaptiveEvents) {
		if !event.failure || !event.strong {
			break
		}
		count++
	}
	return count
}

func (b *destinationBucket) canRecoverAdaptiveLevel(cfg config.SMTPEgressThrottle, now time.Time) bool {
	recovery := time.Duration(cfg.Adaptive.RecoverySeconds) * time.Second
	if !b.lastAdaptiveFailure.IsZero() && now.Sub(b.lastAdaptiveFailure) < recovery {
		return false
	}
	if !b.lastAdaptiveLevelMove.IsZero() && now.Sub(b.lastAdaptiveLevelMove) < recovery {
		return false
	}
	return true
}

func (b *destinationBucket) capAdaptiveTokens(cfg config.SMTPEgressThrottle) {
	capacity := float64(b.effectiveBurst(cfg))
	if b.tokens > capacity {
		b.tokens = capacity
	}
}

func destinationThrottleKeys(sourceIP, domain, host string) []string {
	domain = normalizeDestinationPart(domain)
	host = normalizeDestinationPart(host)
	sourceIP = strings.TrimSpace(sourceIP)
	keys := make([]string, 0, 4)
	if domain != "" {
		keys = append(keys, "domain:"+domain)
		if sourceIP != "" {
			keys = append(keys, fmt.Sprintf("source_domain:%s|%s", sourceIP, domain))
		}
	}
	if host != "" {
		keys = append(keys, "host:"+host)
		if sourceIP != "" {
			keys = append(keys, fmt.Sprintf("source_host:%s|%s", sourceIP, host))
		}
	}
	return keys
}

func destinationCooldownKeys(sourceIP, domain, host string, result DeliveryResult) []string {
	if result.SMTPCode == 421 {
		keys := hostThrottleKeys(sourceIP, host)
		if len(keys) > 0 {
			return keys
		}
	}
	if result.SMTPCode == 0 {
		keys := hostThrottleKeys(sourceIP, host)
		if len(keys) > 0 {
			return keys
		}
	}
	return destinationThrottleKeys(sourceIP, domain, host)
}

func destinationAdaptiveFailureKeys(sourceIP, domain, host string, result DeliveryResult) ([]string, bool) {
	switch {
	case result.SMTPCode == 421 || result.SMTPCode == 0:
		return hostThrottleKeys(sourceIP, host), true
	case isDestinationRatePolicyPressure(result):
		return destinationThrottleKeys(sourceIP, domain, host), true
	default:
		return nil, false
	}
}

func isDestinationRatePolicyPressure(result DeliveryResult) bool {
	if strings.HasPrefix(result.EnhancedCode, "4.7.") {
		return true
	}
	return result.SMTPCode >= 450 && result.SMTPCode <= 452
}

func hostThrottleKeys(sourceIP, host string) []string {
	host = normalizeDestinationPart(host)
	sourceIP = strings.TrimSpace(sourceIP)
	if host == "" {
		return nil
	}
	keys := []string{"host:" + host}
	if sourceIP != "" {
		keys = append(keys, fmt.Sprintf("source_host:%s|%s", sourceIP, host))
	}
	return keys
}

func normalizeDestinationPart(value string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
}
