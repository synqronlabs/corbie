// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooks

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"

	"corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
)

const (
	// fetchBatch is how many events of one listener are delivered at once.
	fetchBatch = 4
	// fetchWait is how long one pull waits for an event.
	fetchWait = 30 * time.Second
	// consumerRetryMin and consumerRetryMax bound the wait before reopening a consumer that could
	// not be read, such as one the control plane has not created yet.
	consumerRetryMin = time.Second
	consumerRetryMax = time.Minute
	// breakerFailures consecutive failed deliveries pause a listener's pulls, so an endpoint that
	// is down is not sent every new event as it arrives. The pause doubles from breakerPauseMin
	// up to breakerPauseMax while failures continue; a success ends it.
	breakerFailures = 5
	breakerPauseMin = 30 * time.Second
	breakerPauseMax = 5 * time.Minute
)

// worker delivers one listener's events from its webhook consumer until it is stopped.
type worker struct {
	svc        *Service
	listenerID uuid.UUID
	// sub is the listener's current webhook, replaced when the endpoint or its URL changes.
	sub     atomic.Pointer[db.ListNotificationWebhooksRow]
	breaker breaker
	cancel  context.CancelFunc
	done    chan struct{}
}

func (w *worker) run(ctx context.Context) {
	defer close(w.done)
	wait := consumerRetryMin
	name := bus.ClientWebhookDurableName(w.listenerID.String())
	for ctx.Err() == nil {
		consumer, err := w.svc.js.Consumer(ctx, bus.ClientNotifyStreamName, name)
		if err == nil {
			wait = consumerRetryMin
			err = w.pull(ctx, consumer)
		}
		if err == nil || ctx.Err() != nil {
			continue
		}
		w.svc.logger.WarnContext(ctx, "webhook consumer unavailable; will retry", "listener_id", w.listenerID, "consumer", name, "retry_in", wait.String(), "err", err)
		if !sleep(ctx, wait) {
			return
		}
		wait = min(wait*2, consumerRetryMax)
	}
}

// pull fetches and delivers batches until ctx ends or the consumer fails.
func (w *worker) pull(ctx context.Context, consumer jetstream.Consumer) error {
	for ctx.Err() == nil {
		if pause := w.breaker.pause(); pause > 0 && !sleep(ctx, pause) {
			return nil
		}
		fetchCtx, cancel := context.WithTimeout(ctx, fetchWait)
		batch, err := consumer.Fetch(fetchBatch, jetstream.FetchContext(fetchCtx))
		if err != nil {
			cancel()
			return fmt.Errorf("fetch webhook events: %w", err)
		}
		var wg sync.WaitGroup
		for msg := range batch.Messages() {
			wg.Go(func() { w.handle(ctx, msg) })
		}
		wg.Wait()
		cancel()
		if err := batch.Error(); err != nil && !isQuietFetchEnd(err) && ctx.Err() == nil {
			return fmt.Errorf("fetch webhook events: %w", err)
		}
	}
	return nil
}

// isQuietFetchEnd reports a fetch that simply ended without events.
func isQuietFetchEnd(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, jetstream.ErrNoMessages)
}

// handle delivers one event and acknowledges it, or schedules its redelivery.
func (w *worker) handle(ctx context.Context, msg jetstream.Msg) {
	sub := w.sub.Load()
	meta, err := msg.Metadata()
	if err != nil {
		// Without metadata the event cannot be identified; redeliver it rather than drop it.
		w.retry(ctx, msg, retrySchedule[0], "event metadata unavailable", 0)
		return
	}
	ev := eventOf(msg, meta, w.listenerID)
	res := result{reason: "endpoint unavailable"}
	target, err := w.svc.endpoints.resolve(ctx, *sub)
	if err == nil {
		res = post(ctx, w.svc.http, target, ev, w.svc.now())
	} else {
		w.svc.logger.WarnContext(ctx, "webhook endpoint could not be resolved; will retry", "tenant_id", sub.TenantID, "listener_id", w.listenerID, "webhook_id", sub.WebhookID, "err", err)
	}
	w.svc.metrics.record(ctx, ev.kind, res)
	if res.delivered {
		w.breaker.success()
		if err := msg.Ack(); err != nil {
			w.svc.logger.WarnContext(ctx, "acknowledge delivered webhook event failed; it may be delivered again", "listener_id", w.listenerID, "event_id", ev.id, "err", err)
		}
		return
	}
	delay := retryDelay(meta.NumDelivered)
	if res.retryAfter > 0 {
		delay = res.retryAfter
	}
	if w.breaker.failure() {
		w.svc.logger.WarnContext(ctx, "webhook endpoint keeps failing; pausing its deliveries",
			"tenant_id", sub.TenantID, "listener_id", w.listenerID, "webhook_id", sub.WebhookID, "reason", res.reason)
	}
	w.retry(ctx, msg, delay, res.reason, res.status)
}

func (w *worker) retry(ctx context.Context, msg jetstream.Msg, delay time.Duration, reason string, status int) {
	w.svc.logger.DebugContext(ctx, "webhook delivery failed; will retry", "listener_id", w.listenerID, "reason", reason, "status", status, "retry_in", delay.String())
	if err := msg.NakWithDelay(delay); err != nil {
		w.svc.logger.WarnContext(ctx, "schedule webhook redelivery failed; it is redelivered after the acknowledgement deadline", "listener_id", w.listenerID, "err", err)
	}
}

// eventOf describes msg as it is delivered. The ID is the producer's event ID when it set one, and
// otherwise the event's stream sequence; both are the same on every redelivery.
func eventOf(msg jetstream.Msg, meta *jetstream.MsgMetadata, listenerID uuid.UUID) event {
	id := strings.TrimSpace(msg.Headers().Get(jetstream.MsgIDHeader))
	if id == "" {
		id = "seq-" + strconv.FormatUint(meta.Sequence.Stream, 10)
	}
	kind := msg.Subject()
	if i := strings.LastIndexByte(kind, '.'); i >= 0 {
		kind = kind[i+1:]
	}
	return event{id: id, kind: kind, listenerID: listenerID.String(), body: msg.Data()}
}

// breaker counts a listener's consecutive failed deliveries.
type breaker struct {
	mu       sync.Mutex
	failures int
	opened   time.Duration
}

// failure counts a failed delivery and reports whether it opened the breaker.
func (b *breaker) failure() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures++
	return b.failures == breakerFailures
}

func (b *breaker) success() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures, b.opened = 0, 0
}

// pause is how long to wait before the next pull: zero while deliveries succeed.
func (b *breaker) pause() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failures < breakerFailures {
		return 0
	}
	if b.opened == 0 {
		b.opened = breakerPauseMin
	} else {
		b.opened = min(b.opened*2, breakerPauseMax)
	}
	return b.opened
}

// sleep waits for d, and reports false if ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
