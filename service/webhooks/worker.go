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
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"corbie.sh/bus"
	"corbie.sh/notify"
	"corbie.sh/routing/httpcall"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

const (
	// fetchBatch is how many events of one subscription are delivered at once.
	fetchBatch = 4
	// fetchWait is how long one pull waits for an event.
	fetchWait = 30 * time.Second
	// consumerRetryMin and consumerRetryMax bound the wait before reopening a consumer that could
	// not be read, such as one the control plane has not created yet.
	consumerRetryMin = time.Second
	consumerRetryMax = time.Minute
	// breakerFailures consecutive failed deliveries pause a subscription's pulls, so an endpoint that
	// is down is not sent every new event as it arrives. The pause doubles from breakerPauseMin
	// up to breakerPauseMax while failures continue; a success ends it.
	breakerFailures = 5
	breakerPauseMin = 30 * time.Second
	breakerPauseMax = 5 * time.Minute
)

// worker delivers one subscription's events from its consumer until it is stopped.
type worker struct {
	svc            *Service
	subscriptionID uuid.UUID
	listenerID     uuid.UUID
	// sub is the subscription's current endpoint and event types, replaced on every refresh.
	sub     atomic.Pointer[db.ListWebhookSubscriptionTargetsRow]
	breaker breaker
	cancel  context.CancelFunc
	done    chan struct{}
}

func (w *worker) run(ctx context.Context) {
	defer close(w.done)
	wait := consumerRetryMin
	name := bus.SubscriptionDurableName(w.subscriptionID.String())
	for ctx.Err() == nil {
		consumer, err := w.svc.js.Consumer(ctx, bus.ClientNotifyStreamName, name)
		if err == nil {
			wait = consumerRetryMin
			err = w.pull(ctx, consumer)
		}
		if err == nil || ctx.Err() != nil {
			continue
		}
		w.svc.logger.WarnContext(ctx, "webhook consumer unavailable; will retry", "subscription_id", w.subscriptionID, "consumer", name, "retry_in", wait.String(), "err", err)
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
			wg.Go(func() {
				// The event carries the trace of the mail operation that produced it.
				msgCtx, span := bus.StartConsumerSpan(ctx, msg)
				defer span.End()
				w.handle(msgCtx, msg)
			})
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
		telemetry.RecordSpanError(trace.SpanFromContext(ctx), errors.New("event metadata unavailable"))
		w.retry(ctx, msg, retrySchedule[0], "", result{reason: "event metadata unavailable", cause: httpcall.RedactError(err, nil)})
		return
	}
	ev := eventOf(msg, meta, w.listenerID)
	if !notify.Selects(sub.EventTypes, ev.kind) {
		// The consumer reads every event of the listener; a type the subscription did not select
		// is acknowledged without being sent.
		if err := msg.Ack(); err != nil {
			w.svc.logger.DebugContext(ctx, "acknowledge unselected webhook event failed; it is skipped again on redelivery", "subscription_id", w.subscriptionID, "err", err)
		}
		return
	}
	res := result{reason: "endpoint unavailable", local: true}
	target, err := w.svc.endpoints.resolve(ctx, *sub)
	if err == nil {
		startedAt := time.Now()
		res = post(ctx, w.svc.http, target, ev, w.svc.now())
		w.svc.metrics.recordDuration(ctx, ev.kind, res, time.Since(startedAt))
	} else {
		w.svc.logger.WarnContext(ctx, "webhook endpoint could not be resolved; will retry", "tenant_id", sub.TenantID, "subscription_id", w.subscriptionID, "listener_id", w.listenerID, "webhook_id", sub.WebhookID, "err", err)
	}
	w.svc.metrics.record(ctx, ev.kind, res)
	recordDeliverySpan(ctx, sub.WebhookID.String(), w.subscriptionID.String(), ev.kind, res)
	if res.delivered {
		w.breaker.success()
		if err := msg.Ack(); err != nil {
			w.svc.logger.WarnContext(ctx, "acknowledge delivered webhook event failed; it may be delivered again", "subscription_id", w.subscriptionID, "event_id", ev.id, "err", err)
		}
		return
	}
	delay := retryDelay(meta.NumDelivered)
	if res.retryAfter > 0 {
		delay = res.retryAfter
	}
	if w.breaker.failure() {
		telemetry.LoggerWithTrace(w.svc.logger, ctx).WarnContext(ctx, "webhook endpoint keeps failing; pausing its deliveries",
			w.failureAttrs(ev.id, res)...)
	}
	w.retry(ctx, msg, delay, ev.id, res)
}

// retry logs why the attempt on eventID failed and schedules msg's redelivery after delay.
func (w *worker) retry(ctx context.Context, msg jetstream.Msg, delay time.Duration, eventID string, res result) {
	args := w.failureAttrs(eventID, res)
	args = append(args, "status", res.status, "retry_in", delay.String(), "will_retry", true)
	telemetry.LoggerWithTrace(w.svc.logger, ctx).InfoContext(ctx, "webhook delivery failed; will retry", args...)
	if err := msg.NakWithDelay(delay); err != nil {
		w.svc.logger.WarnContext(ctx, "schedule webhook redelivery failed; it is redelivered after the acknowledgement deadline", "subscription_id", w.subscriptionID, "err", err)
	}
}

// failureAttrs identifies a failed attempt for the operator log: whose subscription and endpoint,
// which event, the stable reason, and the redacted cause when there is one. eventID is empty when
// the event could not be identified.
func (w *worker) failureAttrs(eventID string, res result) []any {
	args := []any{"subscription_id", w.subscriptionID, "listener_id", w.listenerID}
	if sub := w.sub.Load(); sub != nil {
		args = append(args, "tenant_id", sub.TenantID, "webhook_id", sub.WebhookID)
	}
	if eventID != "" {
		args = append(args, "event_id", eventID)
	}
	args = append(args, "reason", res.reason)
	if res.cause != "" {
		args = append(args, "err", res.cause)
	}
	return args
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

// breaker counts a subscription's consecutive failed deliveries.
type breaker struct {
	mu       sync.Mutex
	failures int
	opened   time.Duration
	// open counts the service's open breakers, for the paused-subscriptions gauge; nil counts nothing.
	open *atomic.Int64
}

// failure counts a failed delivery and reports whether it opened the breaker.
func (b *breaker) failure() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures++
	opened := b.failures == breakerFailures
	if opened && b.open != nil {
		b.open.Add(1)
	}
	return opened
}

func (b *breaker) success() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closeLocked()
}

// closeLocked resets the breaker, counting it closed if it was open.
func (b *breaker) closeLocked() {
	if b.failures >= breakerFailures && b.open != nil {
		b.open.Add(-1)
	}
	b.failures, b.opened = 0, 0
}

// release forgets the breaker when its worker stops, so a stopped subscription is not counted as
// paused.
func (b *breaker) release() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closeLocked()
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

// recordDeliverySpan puts a delivery's result on the event's span. An endpoint that refuses or
// fails is the receiver's outcome, not a Corbie fault, so the span keeps its status unset.
func recordDeliverySpan(ctx context.Context, webhookID, subscriptionID, kind string, res result) {
	attrs := []attribute.KeyValue{
		attribute.String("corbie.webhooks.webhook_id", webhookID),
		attribute.String("corbie.webhooks.subscription_id", subscriptionID),
		attribute.String("corbie.webhooks.event", kind),
		attribute.Bool("corbie.webhooks.delivered", res.delivered),
	}
	if res.status > 0 {
		attrs = append(attrs, attribute.Int("http.response.status_code", res.status))
	}
	if !res.delivered && res.reason != "" {
		attrs = append(attrs, attribute.String("corbie.webhooks.reason", res.reason))
	}
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attrs...)
	if res.local {
		// The reason is a fixed phrase; the cause can name the endpoint, so it stays out of the span.
		telemetry.RecordSpanError(span, errors.New(res.reason))
	}
}
