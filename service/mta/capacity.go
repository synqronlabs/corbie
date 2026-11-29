package mta

import (
	"sync/atomic"

	ravenserver "github.com/synqronlabs/raven/server"
)

// capacity is what a pod has room for: sessions, and bytes in its scratch volume. When either runs
// out, a new session is answered 421, so a transfer never fails midway for lack of space
// (core/docs/design/delivery.md, "Accepting a message"). A nil capacity admits everything.
type capacity struct {
	maxSessions     int64
	maxScratchBytes int64
	sessions        atomic.Int64
	scratchBytes    atomic.Int64
}

func newCapacity(maxSessions int, maxScratchBytes int64) *capacity {
	return &capacity{maxSessions: int64(maxSessions), maxScratchBytes: maxScratchBytes}
}

// errPodBusy is the reply to a session the pod has no room for.
var errPodBusy = &ravenserver.SMTPError{
	Code:         421,
	EnhancedCode: ravenserver.EnhancedCode{4, 3, 2},
	Message:      "too busy, try again later",
}

// admit takes a session slot, or returns errPodBusy when the sessions or the scratch volume are
// used up. Every admitted session calls leave once.
func (c *capacity) admit() error {
	if c == nil {
		return nil
	}
	if c.scratchBytes.Load() >= c.maxScratchBytes {
		return errPodBusy
	}
	if c.sessions.Add(1) > c.maxSessions {
		c.sessions.Add(-1)
		return errPodBusy
	}
	return nil
}

func (c *capacity) leave() {
	if c != nil {
		c.sessions.Add(-1)
	}
}

// useScratch counts n bytes written to scratch, until freeScratch returns them.
func (c *capacity) useScratch(n int64) {
	if c != nil {
		c.scratchBytes.Add(n)
	}
}

func (c *capacity) freeScratch(n int64) {
	if c != nil {
		c.scratchBytes.Add(-n)
	}
}
