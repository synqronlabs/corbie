// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package bus wraps NATS JetStream with Protobuf encoding/decoding
// helpers and a lean publisher/subscriber abstraction used by all services.
package bus

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	"corbie.sh/telemetry"
)

const instrumentationName = "corbie.sh/bus"

var ackErrors, _ = otel.Meter(instrumentationName).Int64Counter(
	"corbie.messaging.ack_errors_total",
	otelmetric.WithDescription("JetStream acknowledgement operation failures."),
)

var consumerLoopErrors, _ = otel.Meter(instrumentationName).Int64Counter(
	"corbie.messaging.consumer_loop_errors_total",
	otelmetric.WithDescription("JetStream consume-loop failures that require reconciliation."),
)

var consumerRecoveries, _ = otel.Meter(instrumentationName).Int64Counter(
	"corbie.messaging.consumer_recoveries_total",
	otelmetric.WithDescription("JetStream consumer reconciliation outcomes."),
)

// Publisher is the interface for publishing Protobuf messages to NATS JetStream.
// Services should depend on this interface rather than *Client directly so that
// test doubles (mocks) can be substituted without a real NATS server.
type Publisher interface {
	Publish(ctx context.Context, subject string, msg proto.Message, opts ...PublishOption) error
}

// DefaultDuplicateWindow is the JetStream de-duplication horizon used for
// hot-path SMTP work. It matches the maximum SMTP egress task lifetime, so an
// ambiguous ingress publish can be retried without producing duplicate work
// while the original task may still be deliverable.
const DefaultDuplicateWindow = 24 * time.Hour

// PublishOption controls JetStream publish behavior.
type PublishOption struct {
	messageID string
}

// WithMessageID sets the Nats-Msg-Id value used by JetStream de-duplication.
func WithMessageID(id string) PublishOption {
	return PublishOption{messageID: strings.TrimSpace(id)}
}

// DedupeMessageID returns a bounded, header-safe NATS message ID from stable
// business identifiers. Callers should include the accepted RFC Message-ID and
// enough logical task dimensions to keep intended fanout distinct, but not
// generated task IDs when retry de-duplication is desired.
func DedupeMessageID(parts ...string) string {
	hash := sha256.New()
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		_, _ = fmt.Fprintf(hash, "%d:", len(trimmed))
		_, _ = hash.Write([]byte(trimmed))
		_, _ = hash.Write([]byte{0})
	}
	return "corbie:" + hex.EncodeToString(hash.Sum(nil))
}

// jetStreamDuplicateMessageConflictCode is the JetStream API error code for a
// message whose Nats-Msg-Id is still being stored. The nats-server does not
// export a constant for it, so the documented API error code is kept here.
const jetStreamDuplicateMessageConflictCode jetstream.ErrorCode = 10158

// IsDuplicateMessageConflict reports whether err says that a message with the
// same Nats-Msg-Id is still being stored by JetStream. Publishers that derive
// the message ID from stable business identity can treat this as a successful,
// de-duplicated publish: another publisher is storing the identical message,
// and republishing it after that completes would be acknowledged as a
// duplicate rather than an error.
func IsDuplicateMessageConflict(err error) bool {
	var apiErr *jetstream.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.ErrorCode == jetStreamDuplicateMessageConflictCode
}

// Client holds a NATS connection and a JetStream context.
// It implements Publisher.
type Client struct {
	nc         *nats.Conn
	js         jetstream.JetStream
	profile    StreamProfile
	consumerMu sync.RWMutex
	consumers  map[*supervisedConsumer]struct{}
}

// Compile-time check: *Client implements Publisher.
var _ Publisher = (*Client)(nil)

// New connects to NATS and returns a ready-to-use Client with the development
// stream profile. The caller is responsible for calling Close when the
// application shuts down.
func New(url string, timeout time.Duration, opts ...nats.Option) (*Client, error) {
	profile, err := StreamProfileForEnvironment("development")
	if err != nil {
		return nil, err
	}
	return newClient(url, timeout, nil, profile, opts...)
}

func newClient(url string, timeout time.Duration, secrets []string, profile StreamProfile, opts ...nats.Option) (*Client, error) {
	opts = append([]nats.Option{nats.Timeout(timeout)}, opts...)

	nc, err := nats.Connect(url, opts...)
	if err != nil {
		return nil, connectionError(url, err, secrets...)
	}

	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("messaging: jetstream init: %w", err)
	}

	return &Client{nc: nc, js: js, profile: profile}, nil
}

// Close stops supervised consumers, then drains and closes the NATS connection.
func (c *Client) Close() {
	if c == nil {
		return
	}
	c.consumerMu.RLock()
	consumers := make([]*supervisedConsumer, 0, len(c.consumers))
	for consumer := range c.consumers {
		consumers = append(consumers, consumer)
	}
	c.consumerMu.RUnlock()
	for _, consumer := range consumers {
		consumer.Stop()
	}
	if c.nc != nil {
		_ = c.nc.Drain()
	}
}

// IsConnected reports whether the underlying NATS connection is currently up.
func (c *Client) IsConnected() bool {
	return c != nil && c.nc != nil && c.nc.IsConnected()
}

// JetStream returns the underlying JetStream context for advanced operations
// such as stream creation in tests.
func (c *Client) JetStream() jetstream.JetStream { return c.js }

// Publish encodes a Protobuf message and publishes it to subject.
func (c *Client) Publish(ctx context.Context, subject string, msg proto.Message, opts ...PublishOption) error {
	b, err := proto.Marshal(msg)
	if err != nil {
		return fmt.Errorf("messaging: marshal: %w", err)
	}
	return c.PublishBytes(ctx, subject, b, opts...)
}

// PublishBytes publishes an encoded message with trace context propagation.
func (c *Client) PublishBytes(ctx context.Context, subject string, data []byte, opts ...PublishOption) error {
	ctx, span := otel.Tracer(instrumentationName).Start(ctx, "nats publish",
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			attribute.String("messaging.system", "nats"),
			attribute.String("messaging.operation.name", "publish"),
			attribute.String("messaging.destination.name", subject),
		),
	)
	defer span.End()

	publishOpts := make([]jetstream.PublishOpt, 0, len(opts))
	for _, opt := range opts {
		if opt.messageID != "" {
			publishOpts = append(publishOpts, jetstream.WithMsgID(opt.messageID))
		}
	}
	msg := nats.NewMsg(subject)
	msg.Data = data
	InjectContext(ctx, msg.Header)
	if _, err := c.js.PublishMsg(ctx, msg, publishOpts...); err != nil {
		wrapped := fmt.Errorf("messaging: publish %q: %w", subject, err)
		span.RecordError(wrapped)
		span.SetStatus(codes.Error, "publish failed")
		return wrapped
	}
	return nil
}

// Durable names a durable pull consumer: its stream, its name, and the subject it filters on.
type Durable struct {
	Stream, Consumer, Subject string
}

// subscribeMaxDeliver is how many times Subscribe's consumer delivers one message before
// JetStream gives up on it.
const subscribeMaxDeliver = 5

// Subscribe creates a durable pull consumer on the given subject.
// handler receives a decoded Protobuf message; returning an error Nacks the message.
func Subscribe[T proto.Message](
	ctx context.Context,
	c *Client,
	durable Durable,
	newMsg func() T,
	handler func(context.Context, T) error,
) (jetstream.ConsumeContext, error) {
	return c.StartConsumer(ctx, durable.Stream, jetstream.ConsumerConfig{
		Name:          durable.Consumer,
		Durable:       durable.Consumer,
		FilterSubject: durable.Subject,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		MaxDeliver:    subscribeMaxDeliver,
		AckWait:       30 * time.Second,
	}, 1, slog.Default(), subscribeHandler(slog.Default(), durable, newMsg, handler))
}

// subscribeHandler decodes each message for handler and settles it: a message that does not
// decode is terminated, one handler fails on is logged and Nacked for redelivery, and the rest
// are acknowledged. The log names the durable and the delivery, never the message's content.
func subscribeHandler[T proto.Message](
	logger *slog.Logger,
	durable Durable,
	newMsg func() T,
	handler func(context.Context, T) error,
) func(context.Context, jetstream.Msg) {
	return func(ctx context.Context, m jetstream.Msg) {
		msg := newMsg()
		if err := proto.Unmarshal(m.Data(), msg); err != nil {
			telemetry.LoggerWithTrace(logger, ctx).ErrorContext(ctx, "messaging decode failed", "subject", durable.Subject, "err", err)
			_ = Term(ctx, logger, m)
			return
		}
		if err := handler(ctx, msg); err != nil {
			telemetry.RecordSpanError(trace.SpanFromContext(ctx), err)
			fields := []any{
				"nats_stream", durable.Stream,
				"nats_consumer", durable.Consumer,
				"nats_subject", m.Subject(),
				"err", err,
			}
			if metadata, metadataErr := m.Metadata(); metadataErr == nil && metadata != nil {
				fields = append(fields,
					"nats_delivery_count", metadata.NumDelivered,
					"will_retry", metadata.NumDelivered < subscribeMaxDeliver,
				)
			}
			telemetry.LoggerWithTrace(logger, ctx).ErrorContext(ctx, "messaging handler failed", fields...)
			_ = Nak(ctx, logger, m)
			return
		}
		_ = Ack(ctx, logger, m)
	}
}

type natsHeaderCarrier struct {
	header nats.Header
}

// Get returns the first header value for key, matching case-insensitively.
func (c natsHeaderCarrier) Get(key string) string {
	for name, values := range c.header {
		if strings.EqualFold(name, key) && len(values) > 0 {
			return values[0]
		}
	}
	return ""
}

// Set stores value under key, replacing any case-insensitive match.
func (c natsHeaderCarrier) Set(key, value string) {
	for name := range c.header {
		if strings.EqualFold(name, key) {
			delete(c.header, name)
		}
	}
	c.header.Set(strings.ToLower(key), value)
}

// Keys lists the header keys in the carrier.
func (c natsHeaderCarrier) Keys() []string {
	keys := make([]string, 0, len(c.header))
	for key := range c.header {
		keys = append(keys, key)
	}
	return keys
}

// InjectContext adds the configured OpenTelemetry propagation fields to header.
func InjectContext(ctx context.Context, header nats.Header) {
	if header == nil {
		return
	}
	otel.GetTextMapPropagator().Inject(ctx, natsHeaderCarrier{header: header})
}

// ExtractContext returns a context containing remote trace state from header.
func ExtractContext(ctx context.Context, header nats.Header) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if header == nil {
		return ctx
	}
	return otel.GetTextMapPropagator().Extract(ctx, natsHeaderCarrier{header: header})
}

// StartConsumerSpan extracts remote context and starts a JetStream processing span.
func StartConsumerSpan(ctx context.Context, msg jetstream.Msg) (context.Context, trace.Span) {
	ctx = ExtractContext(ctx, msg.Headers())
	attrs := []attribute.KeyValue{
		attribute.String("messaging.system", "nats"),
		attribute.String("messaging.operation.name", "process"),
		attribute.String("messaging.destination.name", msg.Subject()),
	}
	if metadata, err := msg.Metadata(); err == nil && metadata != nil {
		attrs = append(attrs,
			attribute.String("messaging.nats.stream", metadata.Stream),
			attribute.String("messaging.nats.consumer", metadata.Consumer),
			attribute.Int64("messaging.nats.delivery_count", int64(metadata.NumDelivered)),     // #nosec G115 -- NATS delivery counters are small
			attribute.Int64("messaging.nats.stream_sequence", int64(metadata.Sequence.Stream)), // #nosec G115 -- NATS sequence numbers are small
		)
	}
	return otel.Tracer(instrumentationName).Start(ctx, "nats process",
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(attrs...),
	)
}

// Consume instruments each delivered message and reports consumer-loop errors.
// Messages are handled one at a time; StartConsumer is the concurrency-aware
// entry point.
func Consume(ctx context.Context, consumer jetstream.Consumer, logger *slog.Logger, handler func(context.Context, jetstream.Msg)) (jetstream.ConsumeContext, error) {
	if logger == nil {
		logger = slog.Default()
	}
	return consume(ctx, consumer, handler, 0, serialDispatch, func(err error) {
		logger.ErrorContext(ctx, "nats consumer failed", "err", err)
	})
}

// dispatcher schedules one unit of message work. It may run the work inline or
// hand it to a bounded worker set, and reports whether the work was accepted.
// The dispatcher owns the acknowledgement keep-alive so it also covers time a
// message waits for a worker slot.
type dispatcher func(msg jetstream.Msg, ackWait time.Duration, run func()) bool

func serialDispatch(msg jetstream.Msg, ackWait time.Duration, run func()) bool {
	stopKeepAlive := startAckKeepAlive(msg, ackWait)
	defer stopKeepAlive()
	run()
	return true
}

// consume instruments each delivered message and reports consumer-loop errors.
// The dispatcher decides whether and how the message runs, so a message it
// declines is left unacknowledged and redelivered after its ack window.
func consume(ctx context.Context, consumer jetstream.Consumer, handler func(context.Context, jetstream.Msg), ackWait time.Duration, dispatch dispatcher, onError func(error)) (jetstream.ConsumeContext, error) {
	return consumer.Consume(func(msg jetstream.Msg) {
		dispatch(msg, ackWait, func() {
			messageCtx, span := StartConsumerSpan(ctx, msg)
			defer span.End()
			handler(messageCtx, msg)
		})
	}, jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) {
		onError(err)
	}))
}

// startAckKeepAlive extends a message's acknowledgement window while a handler
// is still running, so a delivery slower than AckWait is not redelivered and
// sent twice. It starts no goroutine until the first interval elapses, so a
// fast handler pays only for one stopped timer.
func startAckKeepAlive(msg jetstream.Msg, ackWait time.Duration) func() {
	interval := ackKeepAliveInterval(ackWait)
	if interval <= 0 {
		return func() {}
	}
	stop := make(chan struct{})
	var once sync.Once
	timer := time.AfterFunc(interval, func() {
		select {
		case <-stop:
			return
		default:
		}
		_ = msg.InProgress()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				// A failed InProgress after the handler already acknowledged is
				// expected and carries no delivery decision.
				_ = msg.InProgress()
			}
		}
	})
	return func() {
		once.Do(func() {
			timer.Stop()
			close(stop)
		})
	}
}

// ackKeepAliveInterval keeps keep-alive traffic at a third of the AckWait
// window, raising it to a one-second floor only while that stays inside the
// window. It returns zero when the window is too small to subdivide, and the
// caller then keeps no timer at all. Otherwise the interval is always below
// AckWait, so the first in-progress acknowledgement can never arrive after
// redelivery.
func ackKeepAliveInterval(ackWait time.Duration) time.Duration {
	interval := ackWait / 3
	if interval < time.Second && time.Second < ackWait {
		return time.Second
	}
	return interval
}

// Ack acknowledges a message and records acknowledgement failures.
func Ack(ctx context.Context, logger *slog.Logger, msg jetstream.Msg) error {
	return acknowledge(ctx, logger, msg, "ack", 0, msg.Ack)
}

// Nak negatively acknowledges a message and records acknowledgement failures.
func Nak(ctx context.Context, logger *slog.Logger, msg jetstream.Msg) error {
	return acknowledge(ctx, logger, msg, "nak", 0, msg.Nak)
}

// NakWithDelay negatively acknowledges a message after delay and records failures.
func NakWithDelay(ctx context.Context, logger *slog.Logger, msg jetstream.Msg, delay time.Duration) error {
	return acknowledge(ctx, logger, msg, "nak_with_delay", delay, func() error { return msg.NakWithDelay(delay) })
}

// Term permanently stops redelivery of an invalid message and records failures.
func Term(ctx context.Context, logger *slog.Logger, msg jetstream.Msg) error {
	return acknowledge(ctx, logger, msg, "term", 0, msg.Term)
}

func acknowledge(ctx context.Context, logger *slog.Logger, msg jetstream.Msg, action string, delay time.Duration, operation func() error) error {
	if err := operation(); err != nil {
		wrapped := fmt.Errorf("messaging: %s subject %q: %w", action, msg.Subject(), err)
		span := trace.SpanFromContext(ctx)
		span.RecordError(wrapped)
		span.SetStatus(codes.Error, "JetStream acknowledgement failed")
		if ackErrors != nil {
			ackErrors.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("action", action)))
		}
		if logger == nil {
			logger = slog.Default()
		}
		fields := []any{"ack_action", action, "nats_subject", msg.Subject(), "err", wrapped}
		if delay > 0 {
			fields = append(fields, "delay", delay)
		}
		if metadata, metadataErr := msg.Metadata(); metadataErr == nil && metadata != nil {
			fields = append(fields,
				"nats_stream", metadata.Stream,
				"nats_consumer", metadata.Consumer,
				"nats_delivery_count", metadata.NumDelivered,
				"nats_stream_sequence", metadata.Sequence.Stream,
			)
		}
		telemetry.LoggerWithTrace(logger, ctx).ErrorContext(ctx, "nats acknowledgement failed", fields...)
		return wrapped
	}
	return nil
}
