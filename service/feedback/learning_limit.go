// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedback

import (
	"errors"
	"strings"
	"sync"

	"uuid"

	"golang.org/x/time/rate"

	"corbie.sh/config"
)

const (
	maxLearningLimiterEntries = 4096
	missingLearningAuthKey    = "__missing__"
)

var (
	errLearningRateLimited        = errors.New("learning request rate limited")
	errLearningConcurrencyLimited = errors.New("learning request concurrency limited")
)

type learningLimiter struct {
	concurrent chan struct{}

	mu           sync.Mutex
	tick         uint64
	preAuth      map[string]*learningRateBucket
	tenant       map[string]*learningRateBucket
	preAuthRate  rate.Limit
	preAuthBurst int
	tenantRate   rate.Limit
	tenantBurst  int
}

type learningRateBucket struct {
	limiter *rate.Limiter
	tick    uint64
}

func newLearningLimiter(cfg config.SMTPFeedbackLearning) *learningLimiter {
	maxConcurrency := cfg.MaxConcurrency
	if maxConcurrency <= 0 {
		maxConcurrency = config.DefaultSMTPFeedbackLearningMaxConcurrency
	}
	preAuthRate := cfg.PreAuthRatePerMinute
	if preAuthRate <= 0 {
		preAuthRate = config.DefaultSMTPFeedbackLearningPreAuthRatePerMinute
	}
	preAuthBurst := cfg.PreAuthBurst
	if preAuthBurst <= 0 {
		preAuthBurst = config.DefaultSMTPFeedbackLearningPreAuthBurst
	}
	tenantRate := cfg.TenantRatePerMinute
	if tenantRate <= 0 {
		tenantRate = config.DefaultSMTPFeedbackLearningTenantRatePerMinute
	}
	tenantBurst := cfg.TenantBurst
	if tenantBurst <= 0 {
		tenantBurst = config.DefaultSMTPFeedbackLearningTenantBurst
	}
	return &learningLimiter{
		concurrent:   make(chan struct{}, maxConcurrency),
		preAuth:      make(map[string]*learningRateBucket),
		tenant:       make(map[string]*learningRateBucket),
		preAuthRate:  rate.Limit(preAuthRate / 60.0),
		preAuthBurst: preAuthBurst,
		tenantRate:   rate.Limit(tenantRate / 60.0),
		tenantBurst:  tenantBurst,
	}
}

func (l *learningLimiter) acquire() (func(), error) {
	if l == nil || l.concurrent == nil {
		return func() {}, nil
	}
	select {
	case l.concurrent <- struct{}{}:
		return func() { <-l.concurrent }, nil
	default:
		return nil, errLearningConcurrencyLimited
	}
}

func (l *learningLimiter) allowPreAuth(key string) bool {
	if l == nil {
		return true
	}
	key = strings.TrimSpace(key)
	if key == "" {
		key = missingLearningAuthKey
	}
	return l.allow(l.preAuth, key, l.preAuthRate, l.preAuthBurst)
}

func (l *learningLimiter) allowTenant(tenantID uuid.UUID) bool {
	if l == nil || tenantID == uuid.Nil() {
		return true
	}
	return l.allow(l.tenant, tenantID.String(), l.tenantRate, l.tenantBurst)
}

func (l *learningLimiter) allow(buckets map[string]*learningRateBucket, key string, limit rate.Limit, burst int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	bucket := buckets[key]
	if bucket == nil {
		if len(buckets) >= maxLearningLimiterEntries {
			evictOldestLearningBucket(buckets)
		}
		bucket = &learningRateBucket{limiter: rate.NewLimiter(limit, burst)}
		buckets[key] = bucket
	}
	l.tick++
	bucket.tick = l.tick
	return bucket.limiter.Allow()
}

func evictOldestLearningBucket(buckets map[string]*learningRateBucket) {
	var oldestKey string
	var oldestTick uint64
	for key, bucket := range buckets {
		if oldestKey == "" || bucket.tick < oldestTick {
			oldestKey = key
			oldestTick = bucket.tick
		}
	}
	if oldestKey != "" {
		delete(buckets, oldestKey)
	}
}
