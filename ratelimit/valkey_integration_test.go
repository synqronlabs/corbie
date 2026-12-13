// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package ratelimit_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/ratelimit"
	"corbie.sh/testutil"
)

func newValkeyLimiter(t *testing.T) *ratelimit.ValkeyLimiter {
	t.Helper()
	ctx := context.Background()
	limiter, err := ratelimit.NewValkeyLimiter(ctx, ratelimit.ValkeyOptions{
		Addresses: []string{testutil.NewValkey(t)}, KeyPrefix: "test", ForceSingleClient: true,
	})
	require.NoError(t, err)
	t.Cleanup(limiter.Close)
	return limiter
}

// valkeyKey is how the Valkey limiter names a bucket in its errors: the stored key, with the
// limiter's prefix and hash tag, where the memory limiter reports the bucket's own key.
func valkeyKey(bucket string) string { return "test:{rate-limit}:" + bucket }

func limitError(t *testing.T, err error) *ratelimit.Error {
	t.Helper()
	var limited *ratelimit.Error
	require.True(t, errors.As(err, &limited), "want a rate-limit error, got %v", err)
	return limited
}

func TestIntegrationValkeyTokensRunOutAndNameTheBucket(t *testing.T) {
	ctx := context.Background()
	limiter := newValkeyLimiter(t)
	bucket := ratelimit.Bucket{Key: "tenant:a", RatePerMinute: 1, Burst: 2, TokenCost: 1}
	for range 2 {
		_, err := limiter.Reserve(ctx, []ratelimit.Bucket{bucket})
		require.NoError(t, err)
	}
	_, err := limiter.Reserve(ctx, []ratelimit.Bucket{bucket, {Key: "tenant:b", RatePerMinute: 60, Burst: 5, TokenCost: 1}})
	limited := limitError(t, err)
	assert.Equal(t, valkeyKey("tenant:a"), limited.Bucket)
	assert.Greater(t, limited.RetryAfter, time.Duration(0))

	// The refusal spent nothing from the bucket that had room.
	for range 5 {
		_, err := limiter.Reserve(ctx, []ratelimit.Bucket{{Key: "tenant:b", RatePerMinute: 60, Burst: 5, TokenCost: 1}})
		require.NoError(t, err)
	}
}

func TestIntegrationValkeyConcurrencyIsHeldUntilRelease(t *testing.T) {
	ctx := context.Background()
	limiter := newValkeyLimiter(t)
	bucket := ratelimit.Bucket{Key: "pool:x", MaxConcurrency: 1, ConcurrencyCost: 1, StateTTL: time.Minute}
	held, err := limiter.Reserve(ctx, []ratelimit.Bucket{bucket})
	require.NoError(t, err)
	_, err = limiter.Reserve(ctx, []ratelimit.Bucket{bucket})
	assert.Equal(t, valkeyKey("pool:x"), limitError(t, err).Bucket)
	require.NoError(t, held.Release(ctx))
	again, err := limiter.Reserve(ctx, []ratelimit.Bucket{bucket})
	require.NoError(t, err)
	require.NoError(t, again.Release(ctx))
}

func TestIntegrationValkeyPendingTokensRollBackOrCommit(t *testing.T) {
	ctx := context.Background()
	limiter := newValkeyLimiter(t)
	bucket := ratelimit.Bucket{Key: "tenant:p", RatePerMinute: 1, Burst: 1, TokenCost: 1}
	pending, err := limiter.ReservePending(ctx, []ratelimit.Bucket{bucket})
	require.NoError(t, err)
	require.NoError(t, pending.Release(ctx), "a rollback refunds the token")
	committed, err := limiter.ReservePending(ctx, []ratelimit.Bucket{bucket})
	require.NoError(t, err)
	require.NoError(t, committed.Commit(ctx))
	require.NoError(t, committed.Release(ctx), "release after commit is harmless")
	_, err = limiter.Reserve(ctx, []ratelimit.Bucket{bucket})
	assert.Equal(t, valkeyKey("tenant:p"), limitError(t, err).Bucket, "a committed token stays spent")
}

func TestIntegrationValkeyNothingToLimitIsANoop(t *testing.T) {
	ctx := context.Background()
	limiter := newValkeyLimiter(t)
	reservation, err := limiter.Reserve(ctx, []ratelimit.Bucket{{Key: " "}, {Key: "free"}})
	require.NoError(t, err)
	require.NoError(t, reservation.Release(ctx))
}
