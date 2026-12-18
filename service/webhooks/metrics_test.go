// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooks

import (
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBreakerCountsOnlyOpenBreakers(t *testing.T) {
	var open atomic.Int64
	b := breaker{open: &open}
	for range breakerFailures - 1 {
		b.failure()
	}
	assert.Zero(t, open.Load(), "not open below the threshold")
	assert.True(t, b.failure())
	b.failure()
	assert.EqualValues(t, 1, open.Load(), "counted once while open")
	b.success()
	assert.Zero(t, open.Load(), "a success closes it")

	for range breakerFailures {
		b.failure()
	}
	assert.EqualValues(t, 1, open.Load())
	b.release()
	assert.Zero(t, open.Load(), "a stopped worker is not paused")
	b.release()
	assert.Zero(t, open.Load(), "releasing twice does not go negative")
}

func TestStatusClassIsBounded(t *testing.T) {
	assert.Equal(t, "2xx", statusClass(result{status: 204}))
	assert.Equal(t, "5xx", statusClass(result{status: 503}))
	assert.Equal(t, "none", statusClass(result{reason: "timeout"}))
	assert.Equal(t, "none", statusClass(result{status: 999}))
}
