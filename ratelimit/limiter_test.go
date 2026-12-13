// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMemoryReservationRenewalKeepsConcurrencyReserved(t *testing.T) {
	now := time.Now()
	limiter := NewMemoryLimiter(time.Minute)
	limiter.now = func() time.Time { return now }
	bucket := []Bucket{{Key: "source", MaxConcurrency: 1, ConcurrencyCost: 1}}

	reservation, err := limiter.Reserve(context.Background(), bucket)
	require.NoError(t, err)
	renewable := reservation.(RenewableReservation)

	now = now.Add(50 * time.Second)
	require.NoError(t, renewable.Renew(context.Background()))
	now = now.Add(50 * time.Second)
	_, err = limiter.Reserve(context.Background(), bucket)
	require.ErrorIs(t, err, ErrLimited)
}

func TestExpiredReservationReleaseCannotAffectReplacement(t *testing.T) {
	now := time.Now()
	limiter := NewMemoryLimiter(time.Minute)
	limiter.now = func() time.Time { return now }
	bucket := []Bucket{{Key: "source", MaxConcurrency: 1, ConcurrencyCost: 1}}

	oldReservation, err := limiter.Reserve(context.Background(), bucket)
	require.NoError(t, err)
	now = now.Add(time.Minute)
	replacement, err := limiter.Reserve(context.Background(), bucket)
	require.NoError(t, err)

	require.NoError(t, oldReservation.Release(context.Background()))
	_, err = limiter.Reserve(context.Background(), bucket)
	require.ErrorIs(t, err, ErrLimited)
	require.NoError(t, replacement.Release(context.Background()))
}

func TestExpiredReservationCannotBeRenewed(t *testing.T) {
	now := time.Now()
	limiter := NewMemoryLimiter(time.Minute)
	limiter.now = func() time.Time { return now }
	bucket := []Bucket{{Key: "source", MaxConcurrency: 1, ConcurrencyCost: 1}}

	reservation, err := limiter.Reserve(context.Background(), bucket)
	require.NoError(t, err)
	now = now.Add(time.Minute)
	err = reservation.(RenewableReservation).Renew(context.Background())

	assert.ErrorIs(t, err, ErrReservationExpired)
}

func TestMemoryPendingReservationCommitAndRollback(t *testing.T) {
	limiter := NewMemoryLimiter(time.Minute)
	bucket := []Bucket{{Key: "auto-reply", RatePerMinute: 1, Burst: 1, TokenCost: 1}}

	pending, err := limiter.ReservePending(context.Background(), bucket)
	require.NoError(t, err)
	_, err = limiter.ReservePending(context.Background(), bucket)
	require.ErrorIs(t, err, ErrLimited)
	require.NoError(t, pending.Release(context.Background()))

	retry, err := limiter.ReservePending(context.Background(), bucket)
	require.NoError(t, err)
	require.NoError(t, retry.Commit(context.Background()))
	_, err = limiter.ReservePending(context.Background(), bucket)
	require.ErrorIs(t, err, ErrLimited)
}

func TestMemoryBucketStateTTLCanExceedReservationTTL(t *testing.T) {
	now := time.Now()
	limiter := NewMemoryLimiter(time.Minute)
	limiter.now = func() time.Time { return now }
	bucket := []Bucket{{
		Key: "cooldown", RatePerMinute: 1.0 / 120.0, Burst: 1, TokenCost: 1, StateTTL: 2 * time.Hour,
	}}

	reservation, err := limiter.ReservePending(context.Background(), bucket)
	require.NoError(t, err)
	require.NoError(t, reservation.Commit(context.Background()))
	now = now.Add(90 * time.Minute)
	_, err = limiter.ReservePending(context.Background(), bucket)
	require.ErrorIs(t, err, ErrLimited)
}

func TestValkeyRateArgumentPreservesLowPositiveRate(t *testing.T) {
	rate, err := strconv.ParseFloat(formatRatePerMillisecond(0.000001), 64)
	require.NoError(t, err)
	assert.Positive(t, rate)
}
