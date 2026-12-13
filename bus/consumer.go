// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const (
	consumerRetryMinDelay = 500 * time.Millisecond
	consumerRetryMaxDelay = 30 * time.Second
	consumerStartTimeout  = 10 * time.Second
)

// AckPendingForConcurrency returns a JetStream MaxAckPending window with
// headroom above the number of concurrent handlers. A window equal to the
// worker count leaves no room for delayed redelivery, so a full window can
// stall live delivery behind messages waiting to be retried.
func AckPendingForConcurrency(concurrency int) int {
	if concurrency < 1 {
		concurrency = 1
	}
	return concurrency * 2
}

// StartConsumer creates a durable pull consumer and keeps its consume loop
// reconciled until ctx is cancelled or the returned context is stopped.
// concurrency bounds how many messages the consumer's handler processes at
// once; values below 1 are treated as 1.
func (c *Client) StartConsumer(
	ctx context.Context,
	stream string,
	config jetstream.ConsumerConfig,
	concurrency int,
	logger *slog.Logger,
	handler func(context.Context, jetstream.Msg),
) (jetstream.ConsumeContext, error) {
	if c == nil || c.js == nil {
		return nil, fmt.Errorf("messaging: JetStream client is not configured")
	}
	if concurrency < 1 {
		concurrency = 1
	}
	if config.Name == "" {
		config.Name = config.Durable
	}
	if config.Name == "" {
		return nil, fmt.Errorf("messaging: consumer name is empty")
	}
	if config.Durable == "" {
		config.Durable = config.Name
	}
	if config.Durable != config.Name {
		return nil, fmt.Errorf("messaging: consumer name %q does not match durable name %q", config.Name, config.Durable)
	}
	if logger == nil {
		logger = slog.Default()
	}

	consumerCtx, cancel := context.WithCancel(ctx)
	supervisor := &supervisedConsumer{
		client:  c,
		ctx:     consumerCtx,
		cancel:  cancel,
		stream:  stream,
		config:  config,
		logger:  logger,
		handler: handler,
		errors:  make(chan consumerError, 1),
		closed:  make(chan struct{}),
		sem:     make(chan struct{}, concurrency),
	}
	if err := supervisor.start(consumerCtx); err != nil {
		cancel()
		return nil, err
	}
	c.registerConsumer(supervisor)
	go supervisor.run()
	return supervisor, nil
}

// ConsumerHealth reports whether all consumers started through StartConsumer
// currently have an active consume loop.
func (c *Client) ConsumerHealth() error {
	if c == nil {
		return fmt.Errorf("messaging: client is not configured")
	}
	c.consumerMu.RLock()
	defer c.consumerMu.RUnlock()
	for consumer := range c.consumers {
		if !consumer.healthy.Load() {
			return fmt.Errorf("messaging: consumer %q on stream %q is recovering", consumer.config.Name, consumer.stream)
		}
	}
	return nil
}

func (c *Client) registerConsumer(consumer *supervisedConsumer) {
	c.consumerMu.Lock()
	defer c.consumerMu.Unlock()
	if c.consumers == nil {
		c.consumers = make(map[*supervisedConsumer]struct{})
	}
	c.consumers[consumer] = struct{}{}
}

func (c *Client) unregisterConsumer(consumer *supervisedConsumer) {
	c.consumerMu.Lock()
	defer c.consumerMu.Unlock()
	delete(c.consumers, consumer)
}

type supervisedConsumer struct {
	client *Client
	//nolint:containedctx // Consumer lifecycle context, paired with cancel for shutdown.
	ctx     context.Context
	cancel  context.CancelFunc
	stream  string
	config  jetstream.ConsumerConfig
	logger  *slog.Logger
	handler func(context.Context, jetstream.Msg)
	errors  chan consumerError
	closed  chan struct{}
	healthy atomic.Bool

	// sem bounds concurrent handlers. dispatchMu orders the stopping check
	// against wg.Add so shutdown never races a WaitGroup increment.
	sem        chan struct{}
	wg         sync.WaitGroup
	dispatchMu sync.Mutex
	stopping   bool

	mu         sync.Mutex
	current    jetstream.ConsumeContext
	generation uint64
	stopOnce   sync.Once
}

type consumerError struct {
	generation uint64
	err        error
}

func (c *supervisedConsumer) start(ctx context.Context) error {
	consumer, err := c.createDurableConsumer(ctx)
	if err != nil {
		return err
	}

	c.mu.Lock()
	c.generation++
	generation := c.generation
	c.mu.Unlock()
	c.healthy.Store(true)
	consumeCtx, err := consume(c.ctx, consumer, c.handler, c.config.AckWait, c.dispatch, func(err error) {
		select {
		case c.errors <- consumerError{generation: generation, err: err}:
		default:
		}
	})
	if err != nil {
		c.healthy.Store(false)
		return fmt.Errorf("messaging: consume with %q on stream %q: %w", c.config.Name, c.stream, err)
	}

	c.mu.Lock()
	if c.generation == generation {
		c.current = consumeCtx
	}
	c.mu.Unlock()
	return nil
}

func (c *supervisedConsumer) createDurableConsumer(ctx context.Context) (jetstream.Consumer, error) {
	existing, err := c.client.js.Consumer(ctx, c.stream, c.config.Name)
	if err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
		return nil, fmt.Errorf("messaging: inspect consumer %q on stream %q: %w", c.config.Name, c.stream, err)
	}
	if err == nil {
		info, infoErr := existing.Info(ctx)
		if infoErr != nil {
			return nil, fmt.Errorf("messaging: inspect consumer %q on stream %q: %w", c.config.Name, c.stream, infoErr)
		}
		if info.Config.Durable == c.config.Durable && info.Config.InactiveThreshold == c.config.InactiveThreshold {
			c.config.DeliverPolicy = info.Config.DeliverPolicy
			c.config.OptStartSeq = info.Config.OptStartSeq
			c.config.OptStartTime = info.Config.OptStartTime
			consumer, updateErr := c.client.js.CreateOrUpdateConsumer(ctx, c.stream, c.config)
			if updateErr != nil {
				return nil, fmt.Errorf("messaging: update consumer %q on stream %q: %w", c.config.Name, c.stream, updateErr)
			}
			return consumer, nil
		}
		return c.migrateLegacyConsumer(ctx, info)
	}

	consumer, err := c.client.js.CreateOrUpdateConsumer(ctx, c.stream, c.config)
	if err != nil {
		return nil, fmt.Errorf("messaging: create consumer %q on stream %q: %w", c.config.Name, c.stream, err)
	}
	return consumer, nil
}

func (c *supervisedConsumer) migrateLegacyConsumer(ctx context.Context, info *jetstream.ConsumerInfo) (jetstream.Consumer, error) {
	if info.Config.FilterSubject != c.config.FilterSubject {
		return nil, fmt.Errorf("messaging: consumer %q on stream %q has unexpected filter subject %q", c.config.Name, c.stream, info.Config.FilterSubject)
	}
	if info.Delivered.Stream > 0 {
		c.config.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		c.config.OptStartSeq = info.AckFloor.Stream + 1
		c.config.OptStartTime = nil
	}

	c.logger.WarnContext(ctx, "migrating NATS consumer durability settings", "stream", c.stream, "consumer", c.config.Name, "resume_sequence", c.config.OptStartSeq)
	if deleteErr := c.client.js.DeleteConsumer(ctx, c.stream, c.config.Name); deleteErr != nil {
		return nil, fmt.Errorf("messaging: delete legacy consumer %q on stream %q: %w", c.config.Name, c.stream, deleteErr)
	}
	consumer, err := c.client.js.CreateOrUpdateConsumer(ctx, c.stream, c.config)
	if err != nil {
		return nil, fmt.Errorf("messaging: create durable consumer %q on stream %q after migration: %w", c.config.Name, c.stream, err)
	}
	return consumer, nil
}

func (c *supervisedConsumer) run() {
	defer close(c.closed)
	defer c.client.unregisterConsumer(c)
	defer c.healthy.Store(false)

	for {
		select {
		case <-c.ctx.Done():
			// Parent-context cancellation is a hard stop: refuse new work,
			// stop pulling, and let in-flight handlers observe the cancelled
			// context before Closed reports a complete shutdown.
			c.markStopping()
			c.stopCurrent(false)
			c.wg.Wait()
			return
		case consumerErr := <-c.errors:
			if c.ctx.Err() != nil {
				continue
			}
			if !c.isCurrentGeneration(consumerErr.generation) {
				continue
			}
			c.healthy.Store(false)
			consumerLoopErrors.Add(c.ctx, 1)
			c.logger.WarnContext(c.ctx, "nats consumer loop interrupted", "stream", c.stream, "consumer", c.config.Name, "err", consumerErr.err)
			if errors.Is(consumerErr.err, jetstream.ErrConsumerDeleted) || errors.Is(consumerErr.err, jetstream.ErrBadRequest) {
				if c.stopGeneration(consumerErr.generation, false) {
					c.recover()
				}
				continue
			}
			c.reconcile(consumerErr.generation)
		}
	}
}

func (c *supervisedConsumer) reconcile(generation uint64) {
	delay := consumerRetryMinDelay
	for c.ctx.Err() == nil && c.isCurrentGeneration(generation) {
		checkCtx, cancel := context.WithTimeout(c.ctx, consumerStartTimeout)
		_, err := c.client.js.Consumer(checkCtx, c.stream, c.config.Name)
		cancel()
		if err == nil {
			if !c.isCurrentGeneration(generation) {
				return
			}
			c.healthy.Store(true)
			c.logger.InfoContext(c.ctx, "nats consumer loop resumed", "stream", c.stream, "consumer", c.config.Name)
			return
		}
		if errors.Is(err, jetstream.ErrConsumerNotFound) {
			if c.stopGeneration(generation, false) {
				c.recover()
			}
			return
		}

		c.logger.WarnContext(c.ctx, "nats consumer health check failed", "stream", c.stream, "consumer", c.config.Name, "retry_in", delay, "err", err)
		if !waitForConsumerRetry(c.ctx, delay) {
			return
		}
		delay = nextConsumerRetryDelay(delay)
	}
}

func (c *supervisedConsumer) recover() {
	delay := consumerRetryMinDelay
	for c.ctx.Err() == nil {
		startCtx, cancel := context.WithTimeout(c.ctx, consumerStartTimeout)
		err := c.start(startCtx)
		cancel()
		if err == nil {
			consumerRecoveries.Add(c.ctx, 1, metric.WithAttributes(attribute.String("outcome", "success")))
			c.logger.InfoContext(c.ctx, "nats consumer recovered", "stream", c.stream, "consumer", c.config.Name)
			return
		}

		consumerRecoveries.Add(c.ctx, 1, metric.WithAttributes(attribute.String("outcome", "failed")))
		c.logger.WarnContext(c.ctx, "nats consumer recovery failed", "stream", c.stream, "consumer", c.config.Name, "retry_in", delay, "err", err)
		if !waitForConsumerRetry(c.ctx, delay) {
			return
		}
		delay = nextConsumerRetryDelay(delay)
	}
}

func (c *supervisedConsumer) isCurrentGeneration(generation uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current != nil && c.generation == generation
}

func (c *supervisedConsumer) stopGeneration(generation uint64, drain bool) bool {
	c.mu.Lock()
	if c.current == nil || c.generation != generation {
		c.mu.Unlock()
		return false
	}
	current := c.current
	c.current = nil
	c.generation++
	c.mu.Unlock()
	if drain {
		current.Drain()
	} else {
		current.Stop()
	}
	return true
}

func (c *supervisedConsumer) stopCurrent(drain bool) {
	c.mu.Lock()
	current := c.current
	c.current = nil
	c.generation++
	c.mu.Unlock()
	if current == nil {
		return
	}
	if drain {
		current.Drain()
		return
	}
	current.Stop()
}

func waitForConsumerRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func nextConsumerRetryDelay(delay time.Duration) time.Duration {
	delay *= 2
	if delay > consumerRetryMaxDelay {
		return consumerRetryMaxDelay
	}
	return delay
}

// Stop shuts down the consumer without draining in-flight messages.
func (c *supervisedConsumer) Stop() {
	c.shutdown(false)
}

// Drain shuts down the consumer after in-flight messages finish processing.
func (c *supervisedConsumer) Drain() {
	c.shutdown(true)
}

func (c *supervisedConsumer) shutdown(drain bool) {
	c.stopOnce.Do(func() {
		c.healthy.Store(false)
		c.markStopping()
		c.stopCurrent(drain)
		if !drain {
			// A hard stop aborts in-flight handlers through the consumer
			// context, then waits for them before the caller closes shared
			// resources such as the SMTP transport.
			c.cancel()
		}
		c.wg.Wait()
		if drain {
			// Drain lets in-flight handlers finish before cancelling, so a
			// graceful stop acknowledges the work it accepted.
			c.cancel()
		}
	})
	<-c.closed
}

// markStopping refuses new dispatched work. It is safe to call from both the
// run loop and the explicit shutdown path.
func (c *supervisedConsumer) markStopping() {
	c.dispatchMu.Lock()
	c.stopping = true
	c.dispatchMu.Unlock()
}

// dispatch runs one message's work in a bounded worker goroutine. It returns
// immediately so the NATS dispatch loop keeps answering heartbeats; the
// semaphore bounds how many handlers actually run at once, and the server's
// MaxAckPending bounds how many goroutines can wait for a slot. Before shutdown
// it declines new work so the message is redelivered after AckWait rather than
// dropped.
func (c *supervisedConsumer) dispatch(msg jetstream.Msg, ackWait time.Duration, run func()) bool {
	c.dispatchMu.Lock()
	if c.stopping || c.ctx.Err() != nil {
		c.dispatchMu.Unlock()
		return false
	}
	c.wg.Add(1)
	c.dispatchMu.Unlock()
	go func() {
		defer c.wg.Done()
		stopKeepAlive := startAckKeepAlive(msg, ackWait)
		defer stopKeepAlive()
		select {
		case c.sem <- struct{}{}:
		case <-c.ctx.Done():
			return
		}
		defer func() { <-c.sem }()
		run()
	}()
	return true
}

// Closed returns a channel closed when the consumer has fully shut down.
func (c *supervisedConsumer) Closed() <-chan struct{} {
	return c.closed
}
