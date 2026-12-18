// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	messaging "corbie.sh/bus"
	"corbie.sh/delivery/smtp"
	"corbie.sh/telemetry"
)

// A fetch loop takes only as many tasks as its pool's IPs may send now and the machine has room
// for (docs/design/delivery.md, "Edge agents"). It reserves an IP for each task before it
// fetches, so warmup is backpressure: a pool whose IPs are young fetches fewer tasks, and the
// pool's other agents take the rest.

// fetchErrorWait is how long a loop waits after a failed fetch before fetching again.
const fetchErrorWait = 5 * time.Second

// idleWait bounds how long a loop waits for capacity before checking again.
const idleWait = time.Minute

// slots bounds the deliveries in flight on the machine. It is safe for concurrent use.
type slots struct {
	mu    sync.Mutex
	free  int
	freed chan struct{}
}

func newSlots(n int) *slots { return &slots{free: n, freed: make(chan struct{}, 1)} }

// take takes up to n free slots and returns how many it took.
func (s *slots) take(n int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := min(n, s.free)
	s.free -= taken
	return taken
}

// idle returns how many slots are free.
func (s *slots) idle() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.free
}

// give returns n slots.
func (s *slots) give(n int) {
	if n <= 0 {
		return
	}
	s.mu.Lock()
	s.free += n
	s.mu.Unlock()
	select {
	case s.freed <- struct{}{}:
	default:
	}
}

// fetchLoop delivers one pool's tasks until ctx ends, or until it finds the pool has no IP on this
// agent: a pool's IPs change only with the configuration, which restarts the loops.
//
// A pool whose last fetch found nothing reserves one slot for the next, not as many as its IPs
// may send: the machine's slots are shared by every pool, and an idle pool that held them all
// through each wait would starve the others.
func (a *Agent) fetchLoop(ctx context.Context, poolID uuid.UUID, pool *Pool, deliveries *sync.WaitGroup) {
	logger := telemetry.LoggerWithTrace(a.logger, ctx).With("pool_id", poolID.String())
	var consumer jetstream.Consumer
	var failures reserveFailures
	idle := true
	for ctx.Err() == nil {
		if consumer == nil {
			var err error
			if consumer, err = a.js.Consumer(ctx, messaging.PoolStreamName(poolID), messaging.PoolConsumerName); err != nil {
				logger.WarnContext(ctx, "edge pool consumer unavailable", "err", err)
				sleep(ctx, fetchErrorWait)
				continue
			}
		}
		limit := math.MaxInt
		if idle {
			limit = 1
		}
		reservations, err := a.reserve(ctx, poolID, pool, limit)
		if errors.Is(err, errNoIPs) {
			logger.WarnContext(ctx, "edge pool has no IP on this agent; its fetch loop stops until the configuration changes", "err", err)
			return
		}
		if failures.observe(ctx, logger, err) {
			sleep(ctx, idleWait)
			continue
		}
		if len(reservations) == 0 {
			continue
		}
		fetched, err := a.fetch(ctx, consumer, poolID, reservations, deliveries)
		idle = fetched == 0
		if err != nil {
			logger.WarnContext(ctx, "edge fetch failed", "err", err)
			sleep(ctx, fetchErrorWait)
		}
	}
}

// reserveFailures logs a pool's reservation failures when they start and when they end, not at
// every retry, so a lasting failure does not flood the log.
type reserveFailures struct{ failing bool }

// observe records one reservation's outcome and reports whether it failed.
func (f *reserveFailures) observe(ctx context.Context, logger *slog.Logger, err error) bool {
	switch {
	case err != nil && !f.failing:
		logger.WarnContext(ctx, "edge pool reservation failed; retrying", "err", err, "retry_in", idleWait)
	case err == nil && f.failing:
		logger.InfoContext(ctx, "edge pool reservation recovered")
	}
	f.failing = err != nil
	return f.failing
}

// reserve waits until the pool may send and the machine has room, then reserves an IP and a slot
// for each task it may start now, at most limit. It returns nothing when ctx ends, and errNoIPs
// when the pool has no IP on this agent.
func (a *Agent) reserve(ctx context.Context, poolID uuid.UUID, pool *Pool, limit int) ([]*Reservation, error) {
	for ctx.Err() == nil {
		ready, wait, err := pool.Ready(a.now())
		if err != nil {
			return nil, fmt.Errorf("edge: check pool capacity: %w", err)
		}
		reservations, err := a.reserveSlots(pool, min(ready, limit))
		if err != nil {
			return nil, err
		}
		if len(reservations) > 0 {
			return reservations, nil
		}
		started := a.now()
		a.waitForCapacity(ctx, pool, ready, wait)
		a.observer.ObserveCapacityWait(ctx, poolID.String(), a.now().Sub(started))
	}
	return nil, nil
}

// reserveSlots takes up to n of the machine's slots and reserves an IP for each, returning the
// slots it could not reserve an IP for. When a reservation fails, it releases the others and
// returns the error.
func (a *Agent) reserveSlots(pool *Pool, n int) ([]*Reservation, error) {
	taken := a.slots.take(n)
	var reservations []*Reservation
	for range taken {
		reservation, _, err := pool.Reserve(a.now())
		if err != nil {
			for _, reserved := range reservations {
				reserved.Release(a.now(), true)
			}
			a.slots.give(taken)
			return nil, fmt.Errorf("edge: reserve pool IP: %w", err)
		}
		if reservation == nil {
			break
		}
		reservations = append(reservations, reservation)
	}
	a.slots.give(taken - len(reservations))
	return reservations, nil
}

// waitForCapacity waits for a delivery to finish, or for the pool's next send when its IPs are
// paced, or for the machine to free a slot when they are not.
func (a *Agent) waitForCapacity(ctx context.Context, pool *Pool, ready int, wait time.Duration) {
	if wait <= 0 || wait > idleWait {
		wait = idleWait
	}
	var freed <-chan struct{}
	if ready > 0 {
		freed = a.slots.freed
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-pool.changed:
	case <-freed:
	case <-timer.C:
	}
}

// fetch fetches up to one task per reservation and starts a delivery for each, returning the
// reservations no task arrived for. It returns how many tasks it fetched.
func (a *Agent) fetch(ctx context.Context, consumer jetstream.Consumer, poolID uuid.UUID, reservations []*Reservation, deliveries *sync.WaitGroup) (int, error) {
	used := 0
	defer func() {
		for _, unused := range reservations[used:] {
			unused.Release(a.now(), true)
		}
		a.slots.give(len(reservations) - used)
	}()
	batch, err := consumer.Fetch(len(reservations), jetstream.FetchMaxWait(a.cfg.FetchWait))
	if err != nil {
		return 0, err
	}
	for msg := range batch.Messages() {
		reservation := reservations[used]
		reservation.Use()
		used++
		deliveries.Go(func() {
			defer a.slots.give(1)
			// A delivery outlives the agent's stop by up to its timeout, so that stopping drains it.
			taskCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cfg.TaskTimeout)
			defer cancel()
			// The task carries the trace of the transaction that accepted it, so a delivery and
			// each of its retries join that trace instead of starting their own.
			taskCtx = messaging.ExtractContext(taskCtx, msg.Headers())
			taskCtx, span := a.observer.Tracer().Start(taskCtx, "corbie.edge.deliver",
				trace.WithSpanKind(trace.SpanKindConsumer),
				trace.WithAttributes(attribute.String("corbie.edge.pool_id", poolID.String())))
			defer span.End()
			a.sender.Handle(taskCtx, poolID.String(), reservedSource{reservation: reservation, poolID: poolID.String(), now: a.now}, msg)
		})
	}
	if err := batch.Error(); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, jetstream.ErrNoMessages) {
		return used, err
	}
	return used, nil
}

// reservedSource is a reserved IP as the delivery core's source.
type reservedSource struct {
	reservation *Reservation
	poolID      string
	now         func() time.Time
}

func (s reservedSource) DeliverySource() smtp.DeliverySource {
	return smtp.DeliverySource{PublicAddress: s.reservation.Public.String(), BindAddress: s.reservation.Bind.String(), PoolID: s.poolID}
}

func (s reservedSource) Release(refund bool) { s.reservation.Release(s.now(), refund) }

func sleep(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
