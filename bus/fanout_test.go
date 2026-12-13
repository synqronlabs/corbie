// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package bus_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/bus"
)

func TestPublishConcurrentlyOverlapsPublishes(t *testing.T) {
	const n = 4
	var arrived atomic.Int32
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- bus.PublishConcurrently(context.Background(), n, func(ctx context.Context, _ int) error {
			if arrived.Add(1) == n {
				close(release)
			}
			select {
			case <-release:
				return nil
			case <-time.After(5 * time.Second):
				return errors.New("publishes did not overlap")
			}
		})
	}()
	require.NoError(t, <-done)
	assert.Equal(t, int32(n), arrived.Load())
}

func TestPublishConcurrentlyReturnsFirstErrorAndCancelsTheRest(t *testing.T) {
	failure := errors.New("ack failed")
	err := bus.PublishConcurrently(context.Background(), 3, func(ctx context.Context, index int) error {
		if index == 0 {
			return failure
		}
		<-ctx.Done()
		return ctx.Err()
	})
	require.ErrorIs(t, err, failure)
}

func TestPublishConcurrentlyBoundsInFlightPublishes(t *testing.T) {
	var inFlight, peak atomic.Int32
	err := bus.PublishConcurrently(context.Background(), 4*bus.MaxConcurrentPublishes, func(context.Context, int) error {
		current := inFlight.Add(1)
		for {
			seen := peak.Load()
			if current <= seen || peak.CompareAndSwap(seen, current) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		inFlight.Add(-1)
		return nil
	})
	require.NoError(t, err)
	assert.LessOrEqual(t, peak.Load(), int32(bus.MaxConcurrentPublishes))
}
