// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"errors"
	"net/netip"
	"sync"
	"time"
)

// Warmup (core/docs/design/delivery.md, "Warmup and throttling"): each IP has its pool's (day, daily
// cap) steps and a start date. The day's cap is spent as a rate across the day with a
// bounded burst, never as a lump, and the agent counts each IP's sends per UTC day.

const day = 24 * time.Hour

// burstWindow is how much of the day's rate an IP may send at once after a quiet spell.
const burstWindow = 5 * time.Minute

// errNoIPs is returned by a pool with no IP that may send.
var errNoIPs = errors.New("edge: the pool has no active IP on this agent")

// Step caps an IP at DailyCap messages a day from day Day of its warmup, counting the start day as 1.
type Step struct {
	Day      uint32
	DailyCap uint64
}

// Schedule is an IP's warmup. An IP with no steps is warm and has no daily cap.
type Schedule struct {
	Steps     []Step
	StartedAt time.Time
}

// DailyCap returns the IP's cap for the day of now, and false when it has none. Before its first
// step's day, an IP has the first step's cap.
func (s Schedule) DailyCap(now time.Time) (uint64, bool) {
	if len(s.Steps) == 0 {
		return 0, false
	}
	warmupDay := uint32(1)
	if now.After(s.StartedAt) {
		warmupDay = uint32(now.Sub(s.StartedAt)/day) + 1 // #nosec G115 -- a warmup lasts days, not 2^32 of them
	}
	limit := s.Steps[0].DailyCap
	for _, step := range s.Steps {
		if step.Day <= warmupDay {
			limit = step.DailyCap
		}
	}
	return limit, true
}

// sendingIP is one IP's warmup state: today's count, the paced tokens it may spend now, and its
// deliveries in flight.
type sendingIP struct {
	public, bind netip.Addr
	schedule     Schedule
	maxInFlight  int

	date       string
	sent       uint64
	tokens     float64
	lastRefill time.Time
	inFlight   int
	// idle counts reservations no task has used yet. sent includes them, so the pacing and the cap
	// hold their slots, but they are not sends until a task uses them.
	idle     int
	lastSent time.Time
}

// committed returns the day's sends without the reservations still waiting for a task.
func (ip *sendingIP) committed() uint64 {
	return ip.sent - min(ip.sent, uint64(ip.idle)) // #nosec G115 -- idle is never negative
}

func utcDate(now time.Time) string { return now.UTC().Format(time.DateOnly) }

// roll starts a new count when the UTC day has changed since the last send.
func (ip *sendingIP) roll(now time.Time) {
	if today := utcDate(now); ip.date != today {
		ip.date, ip.sent = today, 0
	}
}

// burst returns how many tokens the IP may hold: its rate over the burst window, at least one.
func burst(dailyCap uint64) float64 {
	return max(float64(dailyCap)*burstWindow.Seconds()/day.Seconds(), 1)
}

// refill adds the tokens the IP's rate earned since the last refill, up to its burst.
func (ip *sendingIP) refill(now time.Time, dailyCap uint64) {
	if ip.lastRefill.IsZero() {
		ip.lastRefill, ip.tokens = now, burst(dailyCap)
		return
	}
	if now.After(ip.lastRefill) {
		ip.tokens += float64(dailyCap) * now.Sub(ip.lastRefill).Seconds() / day.Seconds()
		ip.lastRefill = now
	}
	ip.tokens = min(ip.tokens, burst(dailyCap))
}

// ready returns how many deliveries the IP may start now, and otherwise how long until it may
// start one. A full IP waits for a delivery to finish, which wakes the caller, so its wait is zero.
func (ip *sendingIP) ready(now time.Time) (int, time.Duration) {
	ip.roll(now)
	free := ip.maxInFlight - ip.inFlight
	if free <= 0 {
		return 0, 0
	}
	dailyCap, capped := ip.schedule.DailyCap(now)
	if !capped {
		return free, 0
	}
	if ip.sent >= dailyCap {
		tomorrow := now.UTC().Truncate(day).Add(day)
		return 0, tomorrow.Sub(now)
	}
	ip.refill(now, dailyCap)
	if ip.tokens < 1 {
		return 0, time.Duration((1 - ip.tokens) / float64(dailyCap) * float64(day))
	}
	return min(free, int(ip.tokens), int(dailyCap-ip.sent)), 0 // #nosec G115 -- bounded by free
}

// take spends one of the IP's sends.
func (ip *sendingIP) take(now time.Time) {
	ip.sent++
	ip.inFlight++
	ip.idle++
	ip.lastSent = now
	if _, capped := ip.schedule.DailyCap(now); capped {
		ip.tokens--
	}
}

// Pool is the sending state of one pool's IPs on this agent. It is safe for concurrent use.
type Pool struct {
	mu  sync.Mutex
	ips []*sendingIP
	// changed wakes a fetch loop waiting for capacity when a delivery finishes.
	changed chan struct{}
}

// PoolIP is one of a pool's IPs as the agent configures it.
type PoolIP struct {
	Public, Bind netip.Addr
	Schedule     Schedule
	// SentToday seeds today's count, from the agent's own record or the control plane's.
	SentToday   uint64
	MaxInFlight int
}

// NewPool returns the sending state of a pool's IPs at now.
func NewPool(now time.Time, ips []PoolIP) *Pool {
	pool := &Pool{changed: make(chan struct{}, 1)}
	for _, ip := range ips {
		pool.ips = append(pool.ips, &sendingIP{
			public: ip.Public, bind: ip.Bind, schedule: ip.Schedule, maxInFlight: max(ip.MaxInFlight, 1),
			date: utcDate(now), sent: ip.SentToday,
		})
	}
	return pool
}

// Ready returns how many deliveries the pool's IPs may start now, and when it is zero, how long
// until one may start; a zero wait means a delivery finishing frees one.
func (p *Pool) Ready(now time.Time) (int, time.Duration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.ips) == 0 {
		return 0, 0, errNoIPs
	}
	total, wait := 0, time.Duration(0)
	for _, ip := range p.ips {
		n, ipWait := ip.ready(now)
		total += n
		if ipWait > 0 && (wait == 0 || ipWait < wait) {
			wait = ipWait
		}
	}
	if total > 0 {
		return total, 0, nil
	}
	return 0, wait, nil
}

// Reservation is one delivery's hold on an IP, until it is released.
type Reservation struct {
	Public, Bind netip.Addr
	pool         *Pool
	ip           *sendingIP
	used         bool
}

// Use marks the reservation as carrying a task, which makes it one of the IP's sends for the day.
func (r *Reservation) Use() {
	r.pool.mu.Lock()
	defer r.pool.mu.Unlock()
	r.markUsed()
}

// markUsed ends the reservation's idle state. The caller holds the pool's lock.
func (r *Reservation) markUsed() {
	if !r.used {
		r.used = true
		r.ip.idle = max(r.ip.idle-1, 0)
	}
}

// Reserve takes the IP with the most to spend, or returns how long until one may send. A zero wait
// with no reservation means every IP is busy.
func (p *Pool) Reserve(now time.Time) (*Reservation, time.Duration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.ips) == 0 {
		return nil, 0, errNoIPs
	}
	var best *sendingIP
	bestReady, wait := 0, time.Duration(0)
	for _, ip := range p.ips {
		n, ipWait := ip.ready(now)
		if n > bestReady {
			best, bestReady = ip, n
		}
		if ipWait > 0 && (wait == 0 || ipWait < wait) {
			wait = ipWait
		}
	}
	if best == nil {
		return nil, wait, nil
	}
	best.take(now)
	return &Reservation{Public: best.public, Bind: best.bind, pool: p, ip: best}, 0, nil
}

// Release ends the delivery. refund returns its send when it never reached a remote server: an
// attempt no server answered spent nothing of the IP's reputation, and charging it would let a
// destination that refuses every connection starve the deliveries that could succeed.
func (r *Reservation) Release(now time.Time, refund bool) {
	r.pool.mu.Lock()
	r.ip.inFlight = max(r.ip.inFlight-1, 0)
	r.markUsed()
	if refund {
		r.ip.roll(now)
		if r.ip.sent > 0 {
			r.ip.sent--
		}
		if dailyCap, capped := r.ip.schedule.DailyCap(now); capped {
			r.ip.tokens = min(r.ip.tokens+1, burst(dailyCap))
		}
	}
	r.pool.mu.Unlock()
	select {
	case r.pool.changed <- struct{}{}:
	default:
	}
}

// SentToday returns each IP's count for the UTC day of now.
func (p *Pool) SentToday(now time.Time) map[netip.Addr]uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	counts := make(map[netip.Addr]uint64, len(p.ips))
	for _, ip := range p.ips {
		ip.roll(now)
		counts[ip.public] = ip.committed()
	}
	return counts
}

// IPState is what an agent reports about one of a pool's IPs.
type IPState struct {
	Public, Bind netip.Addr
	SentToday    uint64
	Date         string
	LastSent     time.Time
}

// IPs returns the state of the pool's IPs on the UTC day of now.
func (p *Pool) IPs(now time.Time) []IPState {
	p.mu.Lock()
	defer p.mu.Unlock()
	states := make([]IPState, 0, len(p.ips))
	for _, ip := range p.ips {
		ip.roll(now)
		states = append(states, IPState{Public: ip.public, Bind: ip.bind, SentToday: ip.committed(), Date: ip.date, LastSent: ip.lastSent})
	}
	return states
}
