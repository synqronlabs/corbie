// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"math/rand"
	"strings"
	"sync"
	"time"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/delivery"
)

// FailureBackoff returns the least delay before retrying a deferred result: its own retry hint,
// raised for replies that signal a busy or policy-limiting server.
func FailureBackoff(result DeliveryResult) time.Duration {
	backoff := result.RetryAfter
	if result.SMTPCode == 421 {
		backoff = delivery.MaxDuration(backoff, 15*time.Minute)
	}
	if strings.HasPrefix(result.EnhancedCode, "4.7.") {
		backoff = delivery.MaxDuration(backoff, 30*time.Minute)
	}
	if result.SMTPCode >= 450 && result.SMTPCode <= 452 {
		backoff = delivery.MaxDuration(backoff, 5*time.Minute)
	}
	return backoff
}

// Retrier computes how long a deferred task waits before its next attempt. It is safe for
// concurrent use.
type Retrier struct {
	policy delivery.RetryPolicy
	mu     sync.Mutex
	rng    *rand.Rand
}

// NewRetrier returns a Retrier that schedules attempts by policy.
func NewRetrier(policy delivery.RetryPolicy) *Retrier {
	return &Retrier{policy: policy, rng: rand.New(rand.NewSource(time.Now().UnixNano()))} // #nosec G404 -- retry jitter, not security-sensitive
}

// Delay returns the wait before attempt deliveryCount+1 of task: the policy's backoff for the
// attempt, at least minimum, and never past the task's deadline. It is at least a second.
func (r *Retrier) Delay(task *events.SmtpEgressTask, deliveryCount uint64, minimum time.Duration, now time.Time) time.Duration {
	r.mu.Lock()
	delay := r.policy.AttemptBackoff(deliveryCount, r.rng)
	r.mu.Unlock()
	delay = delivery.MaxDuration(delay, minimum)
	if deadline, err := EffectiveDeadline(task); err == nil {
		remaining := deadline.Sub(now)
		if remaining <= 0 {
			return time.Second
		}
		delay = min(delay, remaining)
	}
	return max(delay, time.Second)
}
