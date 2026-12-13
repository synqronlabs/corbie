// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"math/rand"
	"time"

	"corbie.sh/config"
)

type retryRange struct {
	min time.Duration
	max time.Duration
}

// RetryPolicy computes per-attempt backoff windows with jitter from
// configured retry ranges.
type RetryPolicy struct {
	ranges        []retryRange
	jitterPercent int
}

// NewRetryPolicy builds a RetryPolicy from the configured per-attempt
// ranges and jitter percent.
func NewRetryPolicy(cfg config.SMTPEgressRetry) RetryPolicy {
	return RetryPolicy{
		ranges: []retryRange{
			{min: seconds(cfg.Attempt1MinSeconds), max: seconds(cfg.Attempt1MaxSeconds)},
			{min: seconds(cfg.Attempt2MinSeconds), max: seconds(cfg.Attempt2MaxSeconds)},
			{min: seconds(cfg.Attempt3MinSeconds), max: seconds(cfg.Attempt3MaxSeconds)},
			{min: seconds(cfg.Attempt4MinSeconds), max: seconds(cfg.Attempt4MaxSeconds)},
			{min: seconds(cfg.Attempt5MinSeconds), max: seconds(cfg.Attempt5MaxSeconds)},
		},
		jitterPercent: cfg.JitterPercent,
	}
}

func seconds(v int) time.Duration {
	return time.Duration(v) * time.Second
}

// AttemptBackoff returns the jittered backoff for a 1-based delivery count,
// clamping beyond the last range to it.
func (p RetryPolicy) AttemptBackoff(deliveryCount uint64, rng *rand.Rand) time.Duration {
	if deliveryCount == 0 {
		deliveryCount = 1
	}
	index := int(deliveryCount) - 1
	if index >= len(p.ranges) {
		index = len(p.ranges) - 1
	}
	if index < 0 || len(p.ranges) == 0 {
		return time.Minute
	}
	selected := p.ranges[index]
	if selected.max <= selected.min {
		return p.applyJitter(selected.min, rng)
	}
	spread := selected.max - selected.min
	var offset time.Duration
	if rng != nil && spread > 0 {
		offset = time.Duration(rng.Int63n(int64(spread) + 1))
	}
	return p.applyJitter(selected.min+offset, rng)
}

func (p RetryPolicy) applyJitter(delay time.Duration, rng *rand.Rand) time.Duration {
	if delay <= 0 || p.jitterPercent <= 0 || rng == nil {
		return delay
	}
	maxJitter := int64(delay) * int64(p.jitterPercent) / 100
	if maxJitter <= 0 {
		return delay
	}
	delta := rng.Int63n(maxJitter*2+1) - maxJitter
	out := delay + time.Duration(delta)
	if out < time.Second {
		return time.Second
	}
	return out
}

// MaxDuration returns the largest of the given durations, or zero when
// empty.
func MaxDuration(values ...time.Duration) time.Duration {
	var maximum time.Duration
	for _, value := range values {
		if value > maximum {
			maximum = value
		}
	}
	return maximum
}
