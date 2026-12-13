// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package accept

import (
	"errors"
	"sync/atomic"
)

// ErrBusy is returned by Capacity.Admit when the pod has no room for a new session. A service
// answers it 421, so the client tries again, perhaps at another pod.
var ErrBusy = errors.New("accept: pod is at its session or scratch capacity")

// Capacity is what a pod has room for: sessions, and bytes in its scratch volume. When either runs
// out, a new session is refused, so a transfer never fails midway for lack of space
// (core/docs/design/delivery.md, "Accepting a message"). A nil Capacity admits everything. It is
// safe for concurrent use.
type Capacity struct {
	maxSessions     int64
	maxScratchBytes int64
	sessions        atomic.Int64
	scratchBytes    atomic.Int64
}

// NewCapacity returns a Capacity of maxSessions sessions and maxScratchBytes scratch bytes.
func NewCapacity(maxSessions int, maxScratchBytes int64) *Capacity {
	return &Capacity{maxSessions: int64(maxSessions), maxScratchBytes: maxScratchBytes}
}

// Admit takes a session slot, or returns ErrBusy when the sessions or the scratch volume are used
// up. Every admitted session calls Leave once.
func (c *Capacity) Admit() error {
	if c == nil {
		return nil
	}
	if c.scratchBytes.Load() >= c.maxScratchBytes {
		return ErrBusy
	}
	if c.sessions.Add(1) > c.maxSessions {
		c.sessions.Add(-1)
		return ErrBusy
	}
	return nil
}

// Leave returns an admitted session's slot.
func (c *Capacity) Leave() {
	if c != nil {
		c.sessions.Add(-1)
	}
}

// UseScratch counts n bytes written to scratch, until FreeScratch returns them.
func (c *Capacity) UseScratch(n int64) {
	if c != nil {
		c.scratchBytes.Add(n)
	}
}

// FreeScratch returns n bytes counted by UseScratch.
func (c *Capacity) FreeScratch(n int64) {
	if c != nil {
		c.scratchBytes.Add(-n)
	}
}

// ScratchBytes returns the scratch bytes in use.
func (c *Capacity) ScratchBytes() int64 {
	if c == nil {
		return 0
	}
	return c.scratchBytes.Load()
}
