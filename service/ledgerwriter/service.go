// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ledgerwriter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	ledger "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/telemetry"
)

const instrumentationName = "corbie.sh/service/ledgerwriter"

// Options configures the ledger writer: resolved config, logger, JetStream
// client, and ClickHouse writer.
type Options struct {
	Config    config.LedgerWriter
	Logger    *slog.Logger
	Messaging *messaging.Client
	Writer    mailEventWriter
}

// Service consumes mail ledger events and persists them to ClickHouse. Use
// New to construct; Run starts the consumer loop.
type Service struct {
	cfg              config.LedgerWriter
	logger           *slog.Logger
	messaging        *messaging.Client
	writer           mailEventWriter
	metrics          ledgerMetrics
	tracer           trace.Tracer
	healthyConsumers atomic.Int32
}

// New builds the ledger writer, resolving config and wiring observability.
// Missing dependencies return an error.
func New(opts Options) (*Service, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Messaging == nil {
		return nil, fmt.Errorf("ledger writer messaging client is nil")
	}
	if opts.Writer == nil {
		return nil, fmt.Errorf("ledger writer clickhouse writer is nil")
	}
	cfg, err := config.ResolveLedgerWriter(opts.Config)
	if err != nil {
		return nil, err
	}
	metrics, err := newLedgerMetrics(otel.Meter(instrumentationName))
	if err != nil {
		return nil, fmt.Errorf("ledger writer metrics: %w", err)
	}
	return &Service{
		cfg:       cfg,
		logger:    opts.Logger,
		messaging: opts.Messaging,
		writer:    opts.Writer,
		metrics:   metrics,
		tracer:    otel.Tracer(instrumentationName),
	}, nil
}

// Run consumes ledger events and writes them to ClickHouse until the
// context ends. Stream verification failures abort startup.
func (s *Service) Run(ctx context.Context) error {
	if s.tracer != nil {
		var span trace.Span
		ctx, span = s.tracer.Start(ctx, "ledger_writer.run")
		defer span.End()
	}
	if err := s.messaging.VerifyStream(ctx, s.cfg.StreamName, s.cfg.SubjectWildcard); err != nil {
		return err
	}
	configs := []struct {
		consumer jetstream.ConsumerConfig
		batched  bool
	}{
		{consumer: s.consumerConfig(s.cfg.ConsumerName, s.cfg.Subject)},
		{consumer: s.consumerConfig(s.cfg.ConsumerName+"-batch", config.DefaultLedgerWriterBatchSubject), batched: true},
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, len(configs))
	for _, cfg := range configs {
		go func() {
			errCh <- s.runConsumer(runCtx, cfg.consumer, cfg.batched)
		}()
	}
	err := <-errCh
	cancel()
	// The second consumer returns because runCtx was cancelled. Its error is not
	// the one that stopped the service, but a real failure there is worth a log.
	if drainErr := <-errCh; drainErr != nil && !errors.Is(drainErr, context.Canceled) {
		s.logger.Warn("second ledger writer consumer stopped with an error", "err", drainErr)
	}
	return err
}

func (s *Service) consumerConfig(name, subject string) jetstream.ConsumerConfig {
	name = sanitizeConsumerName(name)
	return jetstream.ConsumerConfig{
		Name:            name,
		Durable:         name,
		FilterSubject:   subject,
		DeliverPolicy:   jetstream.DeliverAllPolicy,
		AckPolicy:       jetstream.AckExplicitPolicy,
		AckWait:         time.Duration(s.cfg.AckWaitSeconds) * time.Second,
		MaxAckPending:   s.cfg.MaxPending,
		MaxDeliver:      -1,
		MaxRequestBatch: s.cfg.BatchSize,
	}
}

func (s *Service) runConsumer(ctx context.Context, consumerConfig jetstream.ConsumerConfig, batched bool) error {
	consumer, err := s.messaging.JetStream().CreateOrUpdateConsumer(ctx, s.cfg.StreamName, consumerConfig)
	if err != nil {
		return fmt.Errorf("create ledger writer consumer %q: %w", consumerConfig.Name, err)
	}
	health := consumerHealth{count: &s.healthyConsumers}
	health.up()
	defer health.down()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch, err := consumer.Fetch(s.cfg.BatchSize, jetstream.FetchMaxWait(time.Duration(s.cfg.FlushIntervalMS)*time.Millisecond))
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.logger.Warn("ledger writer fetch failed", "consumer", consumerConfig.Name, "err", err)
			health.down()
			consumer, err = s.recoverConsumer(ctx, consumerConfig)
			if err != nil {
				return err
			}
			health.up()
			continue
		}
		messages, recoverBatch := s.drainBatch(batch, consumerConfig.Name)
		if recoverBatch {
			health.down()
		}
		if err := s.processFetched(ctx, messages, batched); err != nil {
			return err
		}
		if !recoverBatch {
			continue
		}
		consumer, err = s.recoverConsumer(ctx, consumerConfig)
		if err != nil {
			return fmt.Errorf("recover ledger writer consumer after fetch batch error: %w", err)
		}
		health.up()
	}
}

// consumerHealth is one consumer's share of the service's healthy-consumer count: up and down
// change the count only when the consumer's own state changes.
type consumerHealth struct {
	count   *atomic.Int32
	healthy bool
}

func (h *consumerHealth) up() {
	if !h.healthy {
		h.count.Add(1)
		h.healthy = true
	}
}

func (h *consumerHealth) down() {
	if h.healthy {
		h.count.Add(-1)
		h.healthy = false
	}
}

// drainBatch reads a fetched batch's messages and reports whether the batch ended with an error
// (other than cancellation) that calls for recovering the consumer once they are processed.
func (s *Service) drainBatch(batch jetstream.MessageBatch, consumer string) ([]ledgerMessage, bool) {
	var messages []ledgerMessage
	for msg := range batch.Messages() {
		messages = append(messages, msg)
	}
	batchErr := batch.Error()
	if batchErr == nil || errors.Is(batchErr, context.Canceled) {
		return messages, false
	}
	s.logger.Warn("ledger writer fetch batch ended with error", "consumer", consumer, "err", batchErr, "messages", len(messages))
	return messages, true
}

// processFetched processes a batch's messages unless ctx has ended, before or after.
func (s *Service) processFetched(ctx context.Context, messages []ledgerMessage, batched bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(messages) > 0 {
		if batched {
			s.processBatchMessages(ctx, messages)
		} else {
			s.processMessages(ctx, messages)
		}
	}
	return ctx.Err()
}

// ConsumerHealth reports whether the ledger consumer is currently available.
func (s *Service) ConsumerHealth(context.Context) error {
	if s.healthyConsumers.Load() != 2 {
		return fmt.Errorf("ledger writer consumer is not ready")
	}
	return nil
}

func (s *Service) recoverConsumer(ctx context.Context, consumerConfig jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	delay := 500 * time.Millisecond
	for {
		consumer, err := s.messaging.JetStream().CreateOrUpdateConsumer(ctx, s.cfg.StreamName, consumerConfig)
		if err == nil {
			s.logger.InfoContext(ctx, "ledger writer consumer recovered", "stream", s.cfg.StreamName, "consumer", consumerConfig.Name)
			return consumer, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		s.logger.WarnContext(ctx, "ledger writer consumer recovery failed", "stream", s.cfg.StreamName, "consumer", consumerConfig.Name, "retry_in", delay, "err", err)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return nil, ctx.Err()
		case <-timer.C:
		}
		if delay < 30*time.Second {
			delay *= 2
			if delay > 30*time.Second {
				delay = 30 * time.Second
			}
		}
	}
}

type ledgerMessage interface {
	Data() []byte
	Ack() error
	Nak() error
}

type tracedLedgerMessage struct {
	message ledgerMessage
	//nolint:containedctx // Carries the ledger processing span across the pipeline.
	ctx  context.Context
	span trace.Span
}

func (s *Service) processMessages(ctx context.Context, messages []ledgerMessage) {
	s.processDecodedMessages(ctx, messages, false)
}

func (s *Service) processBatchMessages(ctx context.Context, messages []ledgerMessage) {
	s.processDecodedMessages(ctx, messages, true)
}

func (s *Service) processDecodedMessages(ctx context.Context, messages []ledgerMessage, batched bool) {
	startedAt := time.Now()
	links := make([]trace.Link, 0, len(messages))
	for _, message := range messages {
		if jetStreamMessage, ok := message.(jetstream.Msg); ok {
			spanContext := trace.SpanContextFromContext(messaging.ExtractContext(ctx, jetStreamMessage.Headers()))
			if spanContext.IsValid() {
				links = append(links, trace.Link{SpanContext: spanContext})
			}
		}
	}
	tracer := s.tracer
	if tracer == nil {
		tracer = otel.Tracer(instrumentationName)
	}
	ctx, span := tracer.Start(ctx, "ledger_writer.insert_batch", trace.WithLinks(links...))
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	outcome := "inserted"
	defer func() {
		span.SetAttributes(attribute.String("corbie.ledger_writer.outcome", outcome))
		s.metrics.recordBatch(ctx, outcome, len(messages), time.Since(startedAt))
		span.End()
	}()

	rows := make([]mailEventRow, 0, len(messages))
	validMessages := make([]tracedLedgerMessage, 0, len(messages))
	for _, msg := range messages {
		messageCtx := ctx
		var messageSpan trace.Span
		var publisher trace.SpanContext
		if jetStreamMessage, ok := msg.(jetstream.Msg); ok {
			publisher = publisherSpanContext(jetStreamMessage)
			messageCtx, messageSpan = messaging.StartConsumerSpan(ctx, jetStreamMessage)
		}
		messageLogger := telemetry.LoggerWithTrace(s.logger, messageCtx)
		messageRows, eventTimes, err := decodeMailEventRows(msg.Data(), batched)
		if err != nil {
			messageLogger.WarnContext(messageCtx, "ledger writer event rejected", "batched", batched, "err", err)
			s.ackInvalid(messageCtx, msg, "validation")
			endLedgerMessageSpan(messageSpan, "invalid", err)
			continue
		}
		for _, eventTime := range eventTimes {
			s.metrics.recordQueueAge(messageCtx, eventTime)
		}
		rows = append(rows, withTraceID(messageRows, publisher)...)
		validMessages = append(validMessages, tracedLedgerMessage{message: msg, ctx: messageCtx, span: messageSpan})
	}
	if len(rows) == 0 {
		outcome = "invalid"
		return
	}

	insertCtx, cancel := context.WithTimeout(ctx, time.Duration(s.cfg.InsertTimeoutSeconds)*time.Second)
	defer cancel()
	if err := s.writer.InsertMailEvents(insertCtx, rows); err != nil {
		outcome = "failed"
		telemetry.RecordSpanError(span, err)
		logger.ErrorContext(ctx, "ledger writer insert failed", "rows", len(rows), "err", err)
		s.metrics.recordInsert(ctx, "failed", len(rows))
		for _, msg := range validMessages {
			s.nakMessage(msg.ctx, telemetry.LoggerWithTrace(s.logger, msg.ctx), msg.message)
			endLedgerMessageSpan(msg.span, "retry", err)
		}
		return
	}
	for _, msg := range validMessages {
		s.ackMessage(msg.ctx, telemetry.LoggerWithTrace(s.logger, msg.ctx), msg.message)
		endLedgerMessageSpan(msg.span, "inserted", nil)
	}
	s.metrics.recordInsert(ctx, "inserted", len(rows))
}

// publisherSpanContext returns the trace context the message was published in, read from its
// headers alone. The writer's own spans are not a fallback: a row must lead to the trace that
// produced the event, not to the batch that stored it.
func publisherSpanContext(msg jetstream.Msg) trace.SpanContext {
	return trace.SpanContextFromContext(messaging.ExtractContext(context.Background(), msg.Headers()))
}

// withTraceID stamps rows with the trace that published them, so a ledger row leads to its trace.
// Only a sampled trace is recorded: an unsampled one was never exported, and its ID would lead
// nowhere. The publisher's sampling decision is the one that counts, whatever the writer samples.
func withTraceID(rows []mailEventRow, publisher trace.SpanContext) []mailEventRow {
	spanContext := publisher
	if !spanContext.IsValid() || !spanContext.IsSampled() {
		return rows
	}
	traceID := spanContext.TraceID().String()
	for i := range rows {
		rows[i].TraceID = traceID
	}
	return rows
}

func decodeMailEventRows(data []byte, batched bool) ([]mailEventRow, []time.Time, error) {
	if !batched {
		var event ledger.MailEvent
		if err := proto.Unmarshal(data, &event); err != nil {
			return nil, nil, fmt.Errorf("decode mail event: %w", err)
		}
		row, err := mapMailEvent(&event)
		if err != nil {
			return nil, nil, err
		}
		return []mailEventRow{row}, []time.Time{time.UnixMilli(event.GetOccurredAtUnixMs())}, nil
	}
	var batch ledger.MailEventBatch
	if err := proto.Unmarshal(data, &batch); err != nil {
		return nil, nil, fmt.Errorf("decode mail event batch: %w", err)
	}
	if _, err := uuid.Parse(strings.TrimSpace(batch.GetBatchId())); err != nil {
		return nil, nil, fmt.Errorf("batch_id must be a valid UUID: %w", err)
	}
	if len(batch.GetEvents()) == 0 {
		return nil, nil, fmt.Errorf("mail event batch is empty")
	}
	rows := make([]mailEventRow, 0, len(batch.GetEvents()))
	eventTimes := make([]time.Time, 0, len(batch.GetEvents()))
	for index, event := range batch.GetEvents() {
		row, err := mapMailEvent(event)
		if err != nil {
			return nil, nil, fmt.Errorf("validate mail event batch item %d: %w", index, err)
		}
		rows = append(rows, row)
		eventTimes = append(eventTimes, time.UnixMilli(event.GetOccurredAtUnixMs()))
	}
	return rows, eventTimes, nil
}

func endLedgerMessageSpan(span trace.Span, outcome string, err error) {
	if span == nil {
		return
	}
	span.SetAttributes(attribute.String("corbie.ledger_writer.outcome", outcome))
	if err != nil {
		telemetry.RecordSpanError(span, err)
	}
	span.End()
}

func (s *Service) ackInvalid(ctx context.Context, msg ledgerMessage, reason string) {
	s.ackMessage(ctx, telemetry.LoggerWithTrace(s.logger, ctx).With("reason", reason), msg)
	s.metrics.recordInvalid(ctx, reason)
}

func (s *Service) ackMessage(ctx context.Context, logger *slog.Logger, msg ledgerMessage) {
	if jetStreamMessage, ok := msg.(jetstream.Msg); ok {
		_ = messaging.Ack(ctx, logger, jetStreamMessage)
		return
	}
	if err := msg.Ack(); err != nil {
		logger.ErrorContext(ctx, "ledger writer ack failed", "err", err)
	}
}

func (s *Service) nakMessage(ctx context.Context, logger *slog.Logger, msg ledgerMessage) {
	if jetStreamMessage, ok := msg.(jetstream.Msg); ok {
		_ = messaging.Nak(ctx, logger, jetStreamMessage)
		return
	}
	if err := msg.Nak(); err != nil {
		logger.ErrorContext(ctx, "ledger writer nack failed", "err", err)
	}
}

func sanitizeConsumerName(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		value = config.DefaultLedgerWriterConsumerName
	}
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	sanitized := strings.Trim(b.String(), "-")
	if sanitized == "" {
		return config.DefaultLedgerWriterConsumerName
	}
	return sanitized
}

type ledgerMetrics struct {
	inserts       otelmetric.Int64Counter
	invalid       otelmetric.Int64Counter
	batches       otelmetric.Int64Counter
	batchDuration otelmetric.Float64Histogram
	batchSize     otelmetric.Int64Histogram
	queueAge      otelmetric.Float64Histogram
}

func newLedgerMetrics(meter otelmetric.Meter) (ledgerMetrics, error) {
	inserts, err := meter.Int64Counter(
		"corbie.ledger_writer.events",
		otelmetric.WithDescription("Count of ledger events processed by insertion outcome."),
	)
	if err != nil {
		return ledgerMetrics{}, fmt.Errorf("create ledger insert counter: %w", err)
	}
	invalid, err := meter.Int64Counter(
		"corbie.ledger_writer.invalid_messages",
		otelmetric.WithDescription("Count of invalid ledger messages acknowledged without insertion."),
	)
	if err != nil {
		return ledgerMetrics{}, fmt.Errorf("create ledger invalid counter: %w", err)
	}
	batches, err := meter.Int64Counter("corbie.ledger_writer.batches", otelmetric.WithDescription("Ledger insert batch outcomes."))
	if err != nil {
		return ledgerMetrics{}, fmt.Errorf("create ledger batch counter: %w", err)
	}
	batchDuration, err := meter.Float64Histogram("corbie.ledger_writer.batch_duration", otelmetric.WithDescription("Ledger insert batch duration."), otelmetric.WithUnit("s"), telemetry.SlowDuration())
	if err != nil {
		return ledgerMetrics{}, fmt.Errorf("create ledger batch duration: %w", err)
	}
	batchSize, err := meter.Int64Histogram("corbie.ledger_writer.batch_size", otelmetric.WithDescription("Messages processed per ledger batch."), otelmetric.WithUnit("{message}"), telemetry.Count())
	if err != nil {
		return ledgerMetrics{}, fmt.Errorf("create ledger batch size: %w", err)
	}
	queueAge, err := meter.Float64Histogram("corbie.ledger_writer.queue_age", otelmetric.WithDescription("Ledger event age when processing starts."), otelmetric.WithUnit("s"), telemetry.Age())
	if err != nil {
		return ledgerMetrics{}, fmt.Errorf("create ledger queue age: %w", err)
	}
	return ledgerMetrics{inserts: inserts, invalid: invalid, batches: batches, batchDuration: batchDuration, batchSize: batchSize, queueAge: queueAge}, nil
}

func (m ledgerMetrics) recordInsert(ctx context.Context, outcome string, count int) {
	if m.inserts == nil || count <= 0 {
		return
	}
	m.inserts.Add(ctx, int64(count), otelmetric.WithAttributes(attribute.String("outcome", outcome)))
}

func (m ledgerMetrics) recordInvalid(ctx context.Context, reason string) {
	if m.invalid == nil {
		return
	}
	m.invalid.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("reason", reason)))
}

func (m ledgerMetrics) recordBatch(ctx context.Context, outcome string, size int, duration time.Duration) {
	attrs := otelmetric.WithAttributes(attribute.String("outcome", outcome))
	if m.batches != nil {
		m.batches.Add(ctx, 1, attrs)
	}
	if m.batchDuration != nil {
		m.batchDuration.Record(ctx, duration.Seconds(), attrs)
	}
	if m.batchSize != nil {
		m.batchSize.Record(ctx, int64(size), attrs)
	}
}

func (m ledgerMetrics) recordQueueAge(ctx context.Context, occurredAt time.Time) {
	if m.queueAge == nil || occurredAt.IsZero() || occurredAt.Unix() <= 0 {
		return
	}
	age := max(time.Since(occurredAt), 0)
	m.queueAge.Record(ctx, age.Seconds())
}
