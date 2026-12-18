// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package archive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithy "github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/time/rate"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/delivery"
	"corbie.sh/httpguard"
	mailledger "corbie.sh/ledger"
	mailnotify "corbie.sh/notify"
	"corbie.sh/secrets"
	"corbie.sh/store/objectkey"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/spool"
	"corbie.sh/telemetry"
)

const (
	maxTaskAge                   = 24 * time.Hour
	statusPublishTimeout         = 2 * time.Second
	maxBucketLimiterEntries      = 10_000
	concurrencyRetryDelay        = time.Second
	bucketRateLimitedMessage     = "s3 egress destination is rate limited"
	instrumentationName          = "corbie.sh/service/archive"
	defaultS3ObjectContentType   = "message/rfc822"
	defaultS3ObjectUserAgentApp  = "corbie-s3-egress"
	defaultS3StatusMessageLength = 512
)

// Options configures the s3-egress worker: resolved config, logger,
// JetStream client, ledger publisher, storage and webhook dependencies, and the
// spool it reads stored messages from; config names the scratch directory it
// copies each one to while it uploads it. Zero optionals take safe defaults at
// construction.
type Options struct {
	Config          config.S3Egress
	Logger          *slog.Logger
	Messaging       *messaging.Client
	LedgerPublisher mailledger.Publisher
	Queries         storageIntegrationQuerier
	Secrets         storageSecretStore
	Writer          ObjectWriter
	HTTPClient      HTTPDoer
	Messages        MessageReader
	// Notifications publishes client notification attempt events. Nil disables
	// that side channel without disabling mail handling.
	Notifications *mailnotify.Publisher
}

// HTTPDoer sends S3 API requests for the default object writer.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type storageIntegrationQuerier interface {
	GetStorageIntegrationByRef(context.Context, db.GetStorageIntegrationByRefParams) (db.StorageIntegration, error)
	GetTenantHolds(context.Context, uuid.UUID) (db.GetTenantHoldsRow, error)
}

type storageSecretStore interface {
	GetStorageIntegration(context.Context, uuid.UUID, string) (secrets.StorageIntegrationSecret, error)
}

// MessageReader reads a stored message from the spool. *spool.Spool implements it.
type MessageReader interface {
	Get(ctx context.Context, key string, w io.Writer) (spool.Object, error)
}

// ObjectWriter uploads one task's message, body, to its storage destination,
// returning a WriteResult that decides retry or completion.
type ObjectWriter interface {
	WriteObject(ctx context.Context, task *events.S3EgressTask, destination StorageDestination, body *os.File) WriteResult
}

// Service uploads inbound mail to tenant S3-compatible storage with retry
// and status reporting. Use New to construct; Start begins the JetStream
// consumer.
type Service struct {
	cfg             config.S3Egress
	logger          *slog.Logger
	messaging       *messaging.Client
	ledgerPublisher mailledger.Publisher
	queries         storageIntegrationQuerier
	secrets         storageSecretStore
	writer          ObjectWriter
	httpClient      HTTPDoer
	messages        MessageReader
	scratchDir      string
	notifications   *mailnotify.Publisher
	metrics         s3Metrics
	tracer          trace.Tracer
	retry           delivery.RetryPolicy
	limiterMu       sync.Mutex
	limiters        map[string]*bucketLimiter
	rngMu           sync.Mutex
	rng             *rand.Rand
}

// New builds the s3-egress worker, resolving config and wiring the default
// writer, retry, metrics, and limits. Missing dependencies return an error.
func New(opts Options) (*Service, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Messaging == nil {
		return nil, fmt.Errorf("s3 egress messaging client is nil")
	}
	if opts.Queries == nil {
		return nil, fmt.Errorf("s3 egress queries are nil")
	}
	if opts.Secrets == nil {
		return nil, fmt.Errorf("s3 egress secret store is nil")
	}
	if opts.Messages == nil {
		return nil, fmt.Errorf("s3 egress message reader is nil")
	}
	cfg, err := config.ResolveS3Egress(opts.Config)
	if err != nil {
		return nil, err
	}
	httpClient := httpguard.NewStatusCallbackClient(time.Duration(cfg.RequestTimeoutSeconds) * time.Second)
	writer := opts.Writer
	if writer == nil {
		var awsHTTPClient aws.HTTPClient
		if opts.HTTPClient != nil {
			awsHTTPClient = opts.HTTPClient
		}
		writer = AWSObjectWriter{HTTPClient: awsHTTPClient}
	}
	metrics, err := newS3Metrics(otel.Meter(instrumentationName))
	if err != nil {
		return nil, fmt.Errorf("s3 egress metrics: %w", err)
	}
	service := &Service{
		cfg:             cfg,
		logger:          opts.Logger,
		messaging:       opts.Messaging,
		ledgerPublisher: opts.LedgerPublisher,
		queries:         opts.Queries,
		secrets:         opts.Secrets,
		writer:          writer,
		httpClient:      httpClient,
		messages:        opts.Messages,
		scratchDir:      cfg.ScratchDir,
		notifications:   opts.Notifications,
		metrics:         metrics,
		tracer:          otel.Tracer(instrumentationName),
		retry:           delivery.NewRetryPolicy(cfg.Retry),
		limiters:        make(map[string]*bucketLimiter),
		rng:             rand.New(rand.NewSource(time.Now().UnixNano())), // #nosec G404 -- retry jitter only, not security-sensitive
	}
	if service.ledgerPublisher == nil {
		service.ledgerPublisher = opts.Messaging
	}
	return service, nil
}

// Start verifies streams and begins consuming S3 tasks, returning the
// consumer context owned by the caller.
func (s *Service) Start(ctx context.Context) (jetstream.ConsumeContext, error) {
	if err := s.messaging.VerifyStream(ctx, s.cfg.StreamName, s.cfg.Subject); err != nil {
		return nil, err
	}
	if err := mailledger.VerifyStream(ctx, s.messaging); err != nil {
		return nil, err
	}
	// S3_EGRESS is a workqueue stream, which allows one filtered consumer. Every replica shares
	// this durable so a restart reuses it instead of colliding with the previous pod's consumer.
	const consumerName = "s3-egress"
	consumer, err := s.messaging.StartConsumer(ctx, s.cfg.StreamName, jetstream.ConsumerConfig{
		Name:          consumerName,
		Durable:       consumerName,
		FilterSubject: s.cfg.Subject,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       time.Duration(s.cfg.AckWaitSeconds) * time.Second,
		MaxAckPending: messaging.AckPendingForConcurrency(s.cfg.MaxConcurrent),
		MaxDeliver:    -1,
	}, s.cfg.MaxConcurrent, s.logger, func(messageCtx context.Context, msg jetstream.Msg) {
		s.handleMessage(messageCtx, msg)
	})
	if err != nil {
		return nil, fmt.Errorf("start s3 egress consumer: %w", err)
	}
	return consumer, nil
}

func (s *Service) handleMessage(ctx context.Context, msg jetstream.Msg) {
	processingStartedAt := time.Now()
	processingOutcome := "invalid"
	// Without its own tracer the outcome goes on the consumer span, which its owner ends.
	span := trace.SpanFromContext(ctx)
	if s.tracer != nil {
		ctx, span = s.tracer.Start(ctx, "s3.egress.handle_message")
		defer span.End()
	}
	defer func() {
		s.metrics.recordProcessing(ctx, processingOutcome, time.Since(processingStartedAt))
		recordArchiveOutcome(span, processingOutcome)
	}()
	d, ok := s.receive(ctx, msg)
	if !ok {
		return
	}
	processingOutcome = s.process(ctx, d)
}

// recordArchiveOutcome records a delivery's outcome on its span. Failed and invalid
// deliveries are errors; a deferral is a normal retry, and expiry and tenant holds are decisions.
// The recorded error is a fixed phrase: the cause can name a bucket, object key, or storage
// credential, so it stays in the log line that shares this span's trace ID.
func recordArchiveOutcome(span trace.Span, outcome string) {
	span.SetAttributes(attribute.String("corbie.archive.outcome", outcome))
	if outcome == "failed" || outcome == "invalid" {
		telemetry.RecordSpanError(span, errors.New("s3 egress "+outcome))
	}
}

// received is one delivery of an S3 egress task: the message, its decoded task, which delivery of
// it this is, and when handling began.
type received struct {
	msg     jetstream.Msg
	task    *events.S3EgressTask
	attempt uint64
	logger  *slog.Logger
	now     time.Time
}

// receive decodes msg; a message that does not decode is terminated.
func (s *Service) receive(ctx context.Context, msg jetstream.Msg) (received, bool) {
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	var task events.S3EgressTask
	if err := proto.Unmarshal(msg.Data(), &task); err != nil {
		logger.ErrorContext(ctx, "s3 egress decode failed", "err", err)
		s.metrics.recordOutcome(ctx, "invalid", 0)
		_ = messaging.Term(ctx, logger, msg)
		return received{}, false
	}
	s.metrics.recordQueueAge(ctx, time.Unix(task.GetMetadata().GetAcceptedAtUtc(), 0))

	attempt := uint64(1)
	if metadata, err := msg.Metadata(); err == nil && metadata != nil {
		attempt = metadata.NumDelivered
	} else if err != nil {
		logger.WarnContext(ctx, "s3 egress message metadata unavailable", "task_id", task.GetMetadata().GetTaskId(), "err", err)
	}
	return received{msg: msg, task: &task, attempt: attempt, logger: logger, now: time.Now().UTC()}, true
}

// process takes a delivery to its outcome and returns the outcome's name for the processing
// metric.
func (s *Service) process(ctx context.Context, d received) string {
	if err := ValidateTask(d.task, d.now, s.cfg.MaxPayloadBytes); err != nil {
		return s.reject(ctx, d, err)
	}
	if !s.ensureTaskCreatedLedger(ctx, d.logger, d.msg, d.task) {
		return "invalid"
	}
	if outcome, held := s.holdForTenant(ctx, d); held {
		return outcome
	}
	body, outcome := s.readStored(ctx, d)
	if body == nil {
		return outcome
	}
	defer discardScratch(body)

	destination, err := s.resolveDestination(ctx, d.task)
	if err != nil {
		d.logger.ErrorContext(ctx, "s3 egress destination resolution failed", "task_id", d.task.GetMetadata().GetTaskId(), "storage_ref", d.task.GetDestination().GetStorageRef(), "err", err)
		s.settle(ctx, d, settlement{
			status:      StatusOutcomeFailed,
			destination: StorageDestination{StorageRef: d.task.GetDestination().GetStorageRef()},
			result:      WriteResult{Message: err.Error()},
			ledgerAt:    d.now,
			metric:      "failed",
		})
		return "failed"
	}

	release, retryAfter, err := s.reserveDestination(ctx, destination)
	if err != nil {
		delay := s.delayWithinDeadline(d.task, d.attempt, retryAfter, d.now)
		result := WriteResult{
			Status:     WriteStatusDeferred,
			Message:    err.Error(),
			RetryAfter: retryAfter,
			BucketName: destination.BucketName,
			ObjectKey:  d.task.GetDestination().GetObjectKey(),
		}
		// The admission errors are this service's own and name no bucket or object key, so err
		// is logged as it is; message_hash stays for correlation with earlier logs.
		d.logger.InfoContext(ctx, "s3 egress delayed for destination capacity", "task_id", d.task.GetMetadata().GetTaskId(),
			"tenant_id", d.task.GetMetadata().GetTenantId(), "delay", delay, "retryable", true,
			"bucket_hash", telemetry.HashLogValue(destination.BucketName), "message_hash", telemetry.HashLogValue(err.Error()), "err", err)
		s.settle(ctx, d, settlement{status: StatusOutcomeDeferred, destination: destination, result: result, ledgerAt: d.now, metric: "deferred", retry: true, delay: delay})
		return "deferred"
	}
	defer release()
	return s.write(ctx, d, destination, body)
}

// reject settles a task that failed validation: expired, or invalid.
func (s *Service) reject(ctx context.Context, d received, err error) string {
	result := WriteResult{Message: err.Error()}
	if errors.Is(err, errTaskExpired) {
		if !s.ensureTaskCreatedLedger(ctx, d.logger, d.msg, d.task) {
			return "invalid"
		}
		d.logger.WarnContext(ctx, "s3 egress task expired", "task_id", d.task.GetMetadata().GetTaskId())
		s.settle(ctx, d, settlement{status: StatusOutcomeExpired, result: result, ledgerAt: d.now, metric: "expired"})
		return "expired"
	}
	d.logger.ErrorContext(ctx, "s3 egress task invalid", "task_id", d.task.GetMetadata().GetTaskId(), "err", err)
	s.settle(ctx, d, settlement{status: StatusOutcomeFailed, result: result, ledgerAt: d.now, metric: "invalid"})
	return "invalid"
}

// holdForTenant settles a delivery whose tenant is suspended, or defers it when that cannot be
// checked. It reports false when the delivery may go on.
func (s *Service) holdForTenant(ctx context.Context, d received) (string, bool) {
	suspended, err := s.isTenantAccessHeld(ctx, d.task)
	if err != nil {
		d.logger.WarnContext(ctx, "s3 egress tenant suspension check failed", "task_id", d.task.GetMetadata().GetTaskId(), "err", err)
		delay := s.delayWithinDeadline(d.task, d.attempt, time.Minute, d.now)
		result := WriteResult{Status: WriteStatusDeferred, Message: "tenant suspension check failed", RetryAfter: delay}
		s.settle(ctx, d, settlement{status: StatusOutcomeDeferred, result: result, ledgerAt: d.now, metric: "tenant_state_check_failed", retry: true, delay: delay})
		return "tenant_state_check_failed", true
	}
	if !suspended {
		return "", false
	}
	d.logger.WarnContext(ctx, "s3 egress suppressed because tenant is suspended", "task_id", d.task.GetMetadata().GetTaskId(), "tenant_id", d.task.GetMetadata().GetTenantId())
	result := WriteResult{Status: WriteStatusFailed, Message: "tenant suspended"}
	s.settle(ctx, d, settlement{status: StatusOutcomeFailed, result: result, ledgerAt: d.now, metric: "tenant_suspended"})
	return "tenant_suspended", true
}

// write records the attempt, writes the object, and settles the delivery by the write's result.
func (s *Service) write(ctx context.Context, d received, destination StorageDestination, body *os.File) string {
	s.emitStatus(ctx, d, destination, StatusOutcomeAttempted, WriteResult{}, time.Time{})
	if !s.publishLedgerStatus(ctx, d, StatusOutcomeAttempted, 0, d.now) {
		return "invalid"
	}
	requestCtx, cancel := context.WithTimeout(ctx, time.Duration(s.cfg.RequestTimeoutSeconds)*time.Second)
	defer cancel()
	startedAt := time.Now()
	result := s.writer.WriteObject(requestCtx, d.task, destination, body)
	s.metrics.recordUploadDuration(ctx, time.Since(startedAt))
	result = withDestinationDefaults(result, d.task, destination)

	attrs := writeLogAttrs(d.task, destination, result)
	switch result.Status {
	case WriteStatusDelivered:
		d.logger.InfoContext(ctx, "s3 egress delivered", attrs...)
		s.settle(ctx, d, settlement{status: StatusOutcomeDelivered, destination: destination, result: result, ledgerAt: time.Now().UTC(), metric: "delivered"})
		return "delivered"
	case WriteStatusFailed:
		d.logger.WarnContext(ctx, "s3 egress terminal failure", attrs...)
		s.settle(ctx, d, settlement{status: StatusOutcomeFailed, destination: destination, result: result, ledgerAt: time.Now().UTC(), metric: "failed"})
		return "failed"
	default:
		delay := s.delayWithinDeadline(d.task, d.attempt, result.RetryAfter, d.now)
		d.logger.InfoContext(ctx, "s3 egress deferred", append(attrs, "delay", delay)...)
		s.settle(ctx, d, settlement{status: StatusOutcomeDeferred, destination: destination, result: result, ledgerAt: time.Now().UTC(), metric: "deferred", retry: true, delay: delay})
		return "deferred"
	}
}

// writeLogAttrs are the log fields for one write's result. The bucket, the object key, and the
// storage service's message are hashed: an object key is rendered by the tenant's routing script
// and can carry addresses or subjects, and a message or transport error can quote the bucket, the
// key, or the request URL. The error's code, HTTP status, fault, and class come from the SDK's
// typed error and carry none of these, so they are logged as they are.
func writeLogAttrs(task *events.S3EgressTask, destination StorageDestination, result WriteResult) []any {
	attrs := []any{
		"task_id", task.GetMetadata().GetTaskId(),
		"tenant_id", task.GetMetadata().GetTenantId(),
		"bucket_hash", telemetry.HashLogValue(destination.BucketName),
		"object_key_hash", telemetry.HashLogValue(task.GetDestination().GetObjectKey()),
		"status_code", result.StatusCode,
	}
	if result.Status == WriteStatusDelivered && result.ErrorClass == "" {
		return attrs
	}
	return append(attrs,
		"retryable", result.Status == WriteStatusDeferred,
		"error_code", result.ErrorCode,
		"error_fault", result.ErrorFault,
		"error_class", result.ErrorClass,
		"message_hash", telemetry.HashLogValue(result.Message),
	)
}

// settlement is how a delivery ends: the status the client and ledger see, the metric outcome,
// and whether the message is redelivered after delay or acknowledged.
type settlement struct {
	status      StatusOutcome
	destination StorageDestination
	result      WriteResult
	ledgerAt    time.Time
	metric      string
	retry       bool
	delay       time.Duration
}

// settle notifies the client, records the ledger fact, and then, unless the ledger publish
// stopped, counts the outcome and acknowledges the message or redelivers it after the delay.
func (s *Service) settle(ctx context.Context, d received, o settlement) {
	var nextRetryAt time.Time
	if o.retry {
		nextRetryAt = d.now.Add(o.delay)
	}
	s.emitStatus(ctx, d, o.destination, o.status, o.result, nextRetryAt)
	if !s.publishLedgerStatus(ctx, d, o.status, o.result.StatusCode, o.ledgerAt) {
		return
	}
	s.metrics.recordOutcome(ctx, o.metric, o.result.StatusCode)
	if o.retry {
		s.metrics.recordRetryDelay(ctx, o.delay)
		_ = messaging.NakWithDelay(ctx, d.logger, d.msg, o.delay)
		return
	}
	_ = messaging.Ack(ctx, d.logger, d.msg)
}

func (s *Service) ensureTaskCreatedLedger(ctx context.Context, logger *slog.Logger, msg jetstream.Msg, task *events.S3EgressTask) bool {
	if s == nil || s.ledgerPublisher == nil {
		return true
	}
	sourceService, err := mailledger.TaskCreatedSource(task)
	if err != nil {
		logger.ErrorContext(ctx, "s3 egress cannot build task-created ledger fact", "task_id", task.GetMetadata().GetTaskId(), "err", err)
		return true
	}
	originatedAt, err := mailledger.TaskOriginatedAt(task)
	if err != nil {
		logger.ErrorContext(ctx, "s3 egress cannot determine task-created ledger time", "task_id", task.GetMetadata().GetTaskId(), "err", err)
		return true
	}
	event, err := mailledger.TaskCreatedEvent(events.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_S3, sourceService, task, task.GetMetadata().GetMessageRef(), originatedAt)
	if err != nil {
		logger.ErrorContext(ctx, "s3 egress cannot build task-created ledger fact", "task_id", task.GetMetadata().GetTaskId(), "err", err)
		return true
	}
	return s.publishRequiredLedgerEvent(ctx, logger, msg, event, "task-created")
}

func (s *Service) publishLedgerStatus(ctx context.Context, d received, status StatusOutcome, statusCode int, occurredAt time.Time) bool {
	task, logger := d.task, d.logger
	if s == nil || s.ledgerPublisher == nil || task == nil {
		return true
	}
	event, err := mailledger.ExecutionEvent(mailledger.ExecutionInput{
		Channel:       events.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_S3,
		EventType:     mailledger.EventTypeForOutcome(string(status)),
		SourceService: mailledger.SourceS3Egress,
		Task:          task,
		Attempt:       d.attempt,
		StatusCode:    uint32(statusCode), // #nosec G115 -- HTTP status codes are 100-599
		OccurredAt:    occurredAt,
	})
	if err != nil {
		logger.ErrorContext(ctx, "s3 egress cannot build mail ledger fact", "task_id", task.GetMetadata().GetTaskId(), "status", status, "err", err)
		return true
	}
	return s.publishRequiredLedgerEvent(ctx, logger, d.msg, event, string(status))
}

func (s *Service) publishRequiredLedgerEvent(ctx context.Context, logger *slog.Logger, msg jetstream.Msg, event *events.MailEvent, status string) bool {
	if err := mailledger.PublishRequired(ctx, s.ledgerPublisher, event, msg.InProgress); err != nil {
		logger.WarnContext(ctx, "s3 egress required mail ledger publish stopped", "task_id", event.GetTaskId(), "status", status, "err", err)
		return false
	}
	return true
}

// ValidateTask rejects malformed tasks, invalid object keys, oversized
// payloads, or expired deadlines before any storage work.
func ValidateTask(task *events.S3EgressTask, now time.Time, maxPayloadBytes int64) error {
	if task == nil {
		return fmt.Errorf("s3 egress task is nil")
	}
	if err := validateTaskMetadata(task.GetMetadata()); err != nil {
		return err
	}
	if err := validateTaskPayload(task.GetPayload(), maxPayloadBytes); err != nil {
		return err
	}
	if err := validateTaskDestination(task.GetDestination()); err != nil {
		return err
	}
	deadline, err := EffectiveDeadline(task)
	if err != nil {
		return err
	}
	if !now.Before(deadline) {
		return errTaskExpired
	}
	return nil
}

func validateTaskMetadata(metadata *events.EgressMetadata) error {
	if metadata == nil {
		return fmt.Errorf("s3 egress task metadata is nil")
	}
	if strings.TrimSpace(metadata.GetTaskId()) == "" {
		return fmt.Errorf("s3 egress task_id is empty")
	}
	if _, err := uuid.Parse(metadata.GetTenantId()); err != nil {
		return fmt.Errorf("s3 egress tenant_id is invalid: %w", err)
	}
	if _, err := uuid.Parse(metadata.GetListenerId()); err != nil {
		return fmt.Errorf("s3 egress listener_id is invalid: %w", err)
	}
	return nil
}

func validateTaskPayload(payload *events.Payload, maxPayloadBytes int64) error {
	if payload == nil {
		return fmt.Errorf("s3 egress payload is nil")
	}
	if payload.GetEnvelope() == nil {
		return fmt.Errorf("s3 egress payload envelope is nil")
	}
	if strings.TrimSpace(payload.GetSpoolKey()) == "" {
		return fmt.Errorf("s3 egress payload spool_key is empty")
	}
	if payload.GetSizeBytes() <= 0 {
		return fmt.Errorf("s3 egress payload size_bytes must be positive")
	}
	if maxPayloadBytes > 0 && payload.GetSizeBytes() > maxPayloadBytes {
		return fmt.Errorf("s3 egress payload size %d exceeds max_payload_bytes %d", payload.GetSizeBytes(), maxPayloadBytes)
	}
	return nil
}

func validateTaskDestination(destination *events.S3Destination) error {
	if destination == nil {
		return fmt.Errorf("s3 egress destination is nil")
	}
	if strings.TrimSpace(destination.GetStorageRef()) == "" {
		return fmt.Errorf("s3 egress destination storage_ref is empty")
	}
	if err := objectkey.Validate(destination.GetObjectKey()); err != nil {
		return fmt.Errorf("s3 egress destination object_key: %w", err)
	}
	return nil
}

func (s *Service) isTenantAccessHeld(ctx context.Context, task *events.S3EgressTask) (bool, error) {
	if s == nil || s.queries == nil || task == nil {
		return false, nil
	}
	tenantID, err := uuid.Parse(task.GetMetadata().GetTenantId())
	if err != nil {
		return false, fmt.Errorf("parse s3 egress suspension tenant_id: %w", err)
	}
	holds, err := s.queries.GetTenantHolds(ctx, tenantID)
	if err != nil {
		return false, fmt.Errorf("read s3 egress tenant holds: %w", err)
	}
	return holds.Access, nil
}

var errTaskExpired = fmt.Errorf("s3 egress task expired")

// EffectiveDeadline derives the upload deadline from task acceptance plus
// the maximum task age. Missing metadata returns an error.
func EffectiveDeadline(task *events.S3EgressTask) (time.Time, error) {
	if task == nil || task.GetMetadata() == nil {
		return time.Time{}, fmt.Errorf("s3 egress task metadata is required")
	}
	acceptedAtUTC := task.GetMetadata().GetAcceptedAtUtc()
	if acceptedAtUTC <= 0 {
		return time.Time{}, fmt.Errorf("s3 egress accepted_at_utc must be positive")
	}
	return time.Unix(acceptedAtUTC, 0).UTC().Add(maxTaskAge), nil
}

// readStored copies the task's message to a scratch file: its header block, then the stored object,
// which must match the size and digest the task carries. A message that is gone or corrupt fails
// the task, acknowledged; a spool that cannot be read now defers it. On failure it has settled the
// message and returns no file, with the outcome to record.
func (s *Service) readStored(ctx context.Context, d received) (*os.File, string) {
	file, err := s.copyStored(ctx, d.task)
	if err == nil {
		return file, ""
	}
	if errors.Is(err, spool.ErrNotFound) || errors.Is(err, jetstream.ErrDigestMismatch) {
		d.logger.ErrorContext(ctx, "s3 egress stored message unreadable", "task_id", d.task.GetMetadata().GetTaskId(), "err", err)
		s.settle(ctx, d, settlement{status: StatusOutcomeFailed, result: WriteResult{Message: err.Error()}, ledgerAt: d.now, metric: "failed"})
		return nil, "failed"
	}
	d.logger.WarnContext(ctx, "s3 egress spool read failed", "task_id", d.task.GetMetadata().GetTaskId(), "err", err)
	delay := s.delayWithinDeadline(d.task, d.attempt, time.Minute, d.now)
	result := WriteResult{Status: WriteStatusDeferred, Message: "spool read failed", RetryAfter: delay}
	s.settle(ctx, d, settlement{status: StatusOutcomeDeferred, result: result, ledgerAt: d.now, metric: "deferred", retry: true, delay: delay})
	return nil, "deferred"
}

// copyStored writes the task's header block and stored object to a new scratch file, rewound for
// reading.
func (s *Service) copyStored(ctx context.Context, task *events.S3EgressTask) (*os.File, error) {
	file, err := os.CreateTemp(s.scratchDir, "archive-*.eml")
	if err != nil {
		return nil, fmt.Errorf("s3 egress scratch file: %w", err)
	}
	payload := task.GetPayload()
	_, err = file.Write(task.GetHeaderBlock())
	var object spool.Object
	if err == nil {
		object, err = s.messages.Get(ctx, payload.GetSpoolKey(), file)
	}
	if err == nil && (object.Size != payload.GetSizeBytes() || !bytes.Equal(object.SHA256, payload.GetSha256())) {
		err = fmt.Errorf("%w: the stored message does not match the task", jetstream.ErrDigestMismatch)
	}
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		discardScratch(file)
		return nil, err
	}
	return file, nil
}

func discardScratch(file *os.File) {
	_ = file.Close()
	_ = os.Remove(file.Name())
}

// StorageDestination carries the resolved bucket, credentials, and key for
// one upload. Secrets stay server-side and never leave the worker.
type StorageDestination struct {
	TenantID       uuid.UUID
	StorageRef     string
	BucketName     string
	Region         string
	EndpointURL    string
	AccessKey      string
	SecretKey      string
	ForcePathStyle bool
}

func (s *Service) resolveDestination(ctx context.Context, task *events.S3EgressTask) (StorageDestination, error) {
	if s.queries == nil {
		return StorageDestination{}, fmt.Errorf("s3 egress queries are nil")
	}
	if s.secrets == nil {
		return StorageDestination{}, fmt.Errorf("s3 egress secret store is nil")
	}
	tenantID, err := uuid.Parse(task.GetMetadata().GetTenantId())
	if err != nil {
		return StorageDestination{}, err
	}
	storageRef := strings.TrimSpace(task.GetDestination().GetStorageRef())
	integration, err := s.queries.GetStorageIntegrationByRef(ctx, db.GetStorageIntegrationByRefParams{
		TenantID:   tenantID,
		StorageRef: storageRef,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return StorageDestination{}, fmt.Errorf("s3 storage integration %q not found", storageRef)
		}
		return StorageDestination{}, fmt.Errorf("get s3 storage integration %q: %w", storageRef, err)
	}
	if !storageIntegrationActive(integration) {
		return StorageDestination{}, fmt.Errorf("s3 storage integration %q is inactive", storageRef)
	}
	secret, err := s.secrets.GetStorageIntegration(ctx, tenantID, integration.VaultPath)
	if err != nil {
		return StorageDestination{}, fmt.Errorf("read s3 storage integration secret %q: %w", storageRef, err)
	}
	destination := StorageDestination{
		TenantID:       tenantID,
		StorageRef:     storageRef,
		BucketName:     strings.TrimSpace(secret.BucketName),
		Region:         strings.TrimSpace(secret.Region),
		EndpointURL:    strings.TrimRight(strings.TrimSpace(secret.EndpointURL), "/"),
		AccessKey:      strings.TrimSpace(secret.AccessKey),
		SecretKey:      strings.TrimSpace(secret.SecretKey),
		ForcePathStyle: secret.ForcePathStyle,
	}
	if err := validateDestination(destination); err != nil {
		return StorageDestination{}, err
	}
	return destination, nil
}

func storageIntegrationActive(integration db.StorageIntegration) bool {
	return integration.IsActive != nil && *integration.IsActive
}

func validateDestination(destination StorageDestination) error {
	if destination.BucketName == "" {
		return fmt.Errorf("s3 storage integration bucket_name is empty")
	}
	if destination.Region == "" {
		return fmt.Errorf("s3 storage integration region is empty")
	}
	if destination.AccessKey == "" {
		return fmt.Errorf("s3 storage integration access_key is empty")
	}
	if destination.SecretKey == "" {
		return fmt.Errorf("s3 storage integration secret_key is empty")
	}
	if destination.EndpointURL == "" {
		return nil
	}
	parsed, err := url.Parse(destination.EndpointURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return fmt.Errorf("s3 storage integration endpoint_url is invalid")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("s3 storage integration endpoint_url must not include query or fragment")
	}
	return nil
}

func (s *Service) reserveDestination(ctx context.Context, destination StorageDestination) (func(), time.Duration, error) {
	select {
	case <-ctx.Done():
		return nil, 0, fmt.Errorf("s3 egress destination admission: %w", ctx.Err())
	default:
	}
	limiter, err := s.destinationLimiter(destination)
	if err != nil {
		return nil, concurrencyRetryDelay, err
	}
	select {
	case limiter.concurrent <- struct{}{}:
	default:
		return nil, concurrencyRetryDelay, fmt.Errorf("s3 egress destination concurrency limit reached")
	}
	reservation := limiter.rate.Reserve()
	if !reservation.OK() {
		<-limiter.concurrent
		return nil, concurrencyRetryDelay, errors.New(bucketRateLimitedMessage)
	}
	if delay := reservation.Delay(); delay > 0 {
		reservation.Cancel()
		<-limiter.concurrent
		return nil, delay, errors.New(bucketRateLimitedMessage)
	}
	return func() { <-limiter.concurrent }, 0, nil
}

func (s *Service) destinationLimiter(destination StorageDestination) (*bucketLimiter, error) {
	key, err := destinationBucketKey(destination)
	if err != nil {
		return nil, err
	}
	s.limiterMu.Lock()
	defer s.limiterMu.Unlock()
	if s.limiters == nil {
		s.limiters = make(map[string]*bucketLimiter)
	}
	limiter := s.limiters[key]
	if limiter == nil {
		if len(s.limiters) >= maxBucketLimiterEntries && !evictOldestIdleBucketLimiter(s.limiters) {
			return nil, fmt.Errorf("s3 egress destination limiter capacity reached")
		}
		limiter = &bucketLimiter{
			rate:       rate.NewLimiter(rate.Limit(s.cfg.PerBucketRatePerSecond), s.cfg.PerBucketBurst),
			concurrent: make(chan struct{}, s.cfg.PerBucketMaxConcurrency),
			lastUsed:   time.Now(),
		}
		s.limiters[key] = limiter
	}
	limiter.lastUsed = time.Now()
	return limiter, nil
}

type bucketLimiter struct {
	rate       *rate.Limiter
	concurrent chan struct{}
	lastUsed   time.Time
}

func evictOldestIdleBucketLimiter(limiters map[string]*bucketLimiter) bool {
	var oldestKey string
	var oldestTime time.Time
	for key, limiter := range limiters {
		if len(limiter.concurrent) > 0 {
			continue
		}
		if oldestKey == "" || limiter.lastUsed.Before(oldestTime) {
			oldestKey = key
			oldestTime = limiter.lastUsed
		}
	}
	if oldestKey == "" {
		return false
	}
	delete(limiters, oldestKey)
	return true
}

func destinationBucketKey(destination StorageDestination) (string, error) {
	bucket := strings.ToLower(strings.TrimSpace(destination.BucketName))
	if bucket == "" {
		return "", fmt.Errorf("s3 egress destination bucket is empty")
	}
	return endpointHost(destination) + "/" + bucket, nil
}

func endpointHost(destination StorageDestination) string {
	if destination.EndpointURL != "" {
		if parsed, err := url.Parse(destination.EndpointURL); err == nil && parsed.Hostname() != "" {
			return strings.ToLower(parsed.Hostname())
		}
	}
	region := strings.ToLower(strings.TrimSpace(destination.Region))
	if region == "" {
		return "aws"
	}
	return "s3." + region + ".amazonaws.com"
}

func (s *Service) delayWithinDeadline(task *events.S3EgressTask, deliveryCount uint64, minimum time.Duration, now time.Time) time.Duration {
	s.rngMu.Lock()
	delay := s.retry.AttemptBackoff(deliveryCount, s.rng)
	s.rngMu.Unlock()
	delay = delivery.MaxDuration(delay, minimum)
	if deadline, err := EffectiveDeadline(task); err == nil {
		remaining := deadline.Sub(now)
		if remaining <= 0 {
			return time.Second
		}
		if delay > remaining {
			delay = remaining
		}
	}
	if delay < time.Second {
		return time.Second
	}
	return delay
}

// WriteStatus is the upload outcome driving retry: delivered ends the task,
// deferred retries, failed ends it as failed.
type WriteStatus string

// Object-write outcomes reported in WriteResult.
const (
	WriteStatusDelivered WriteStatus = "delivered"
	WriteStatusDeferred  WriteStatus = "deferred"
	WriteStatusFailed    WriteStatus = "failed"
)

// WriteResult reports one upload attempt: status, HTTP outcome, error
// detail, retry hint, and the bucket/key written.
type WriteResult struct {
	Status     WriteStatus
	StatusCode int
	ErrorCode  string
	// ErrorFault is the SDK's attribution of an API error: client, server, or unknown.
	ErrorFault string
	// ErrorClass is what kind of failure the write met: api, transport, timeout, canceled, or
	// other. It is empty for a write that met no error.
	ErrorClass string
	Message    string
	RetryAfter time.Duration
	BucketName string
	ObjectKey  string
}

func withDestinationDefaults(result WriteResult, task *events.S3EgressTask, destination StorageDestination) WriteResult {
	if result.Status == "" {
		result.Status = WriteStatusDeferred
	}
	if result.BucketName == "" {
		result.BucketName = destination.BucketName
	}
	if result.ObjectKey == "" && task != nil && task.GetDestination() != nil {
		result.ObjectKey = task.GetDestination().GetObjectKey()
	}
	return result
}

// AWSObjectWriter uploads spool files via the S3 API with conditional
// create semantics. A nil HTTPClient uses the default transport.
type AWSObjectWriter struct {
	HTTPClient aws.HTTPClient
}

// WriteObject streams the task's message to its destination key,
// classifying API errors into delivered, deferred, or failed results.
// A pre-existing key counts as delivered for idempotent retry.
func (w AWSObjectWriter) WriteObject(ctx context.Context, task *events.S3EgressTask, destination StorageDestination, body *os.File) WriteResult {
	client := w.client(destination)
	_, err := client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(destination.BucketName),
		Key:           aws.String(task.GetDestination().GetObjectKey()),
		Body:          body,
		ContentLength: aws.Int64(int64(len(task.GetHeaderBlock())) + task.GetPayload().GetSizeBytes()),
		ContentType:   aws.String(defaultS3ObjectContentType),
		IfNoneMatch:   aws.String("*"),
		Metadata: map[string]string{
			"task-id":         task.GetMetadata().GetTaskId(),
			"tenant-id":       task.GetMetadata().GetTenantId(),
			"listener-id":     task.GetMetadata().GetListenerId(),
			"accepted-at-utc": fmt.Sprintf("%d", task.GetMetadata().GetAcceptedAtUtc()),
		},
	})
	if err != nil {
		result := classifyS3WriteError(err)
		result.BucketName = destination.BucketName
		result.ObjectKey = task.GetDestination().GetObjectKey()
		return result
	}
	return WriteResult{Status: WriteStatusDelivered, StatusCode: http.StatusOK, BucketName: destination.BucketName, ObjectKey: task.GetDestination().GetObjectKey()}
}

func (w AWSObjectWriter) client(destination StorageDestination) *s3.Client {
	awsCfg := aws.Config{
		Region:      destination.Region,
		Credentials: aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(destination.AccessKey, destination.SecretKey, "")),
		HTTPClient:  w.HTTPClient,
		Retryer: func() aws.Retryer {
			return aws.NopRetryer{}
		},
	}
	return s3.NewFromConfig(awsCfg, func(options *s3.Options) {
		options.AppID = defaultS3ObjectUserAgentApp
		options.UsePathStyle = destination.ForcePathStyle
		options.Retryer = aws.NopRetryer{}
		if destination.EndpointURL != "" {
			options.BaseEndpoint = aws.String(destination.EndpointURL)
		}
	})
}

func classifyS3WriteError(err error) WriteResult {
	result := WriteResult{
		Status:     WriteStatusDeferred,
		ErrorClass: s3ErrorClass(err),
		Message:    truncateStatusText(err.Error(), defaultS3StatusMessageLength),
	}
	var statusCoder interface{ HTTPStatusCode() int }
	if errors.As(err, &statusCoder) {
		result.StatusCode = statusCoder.HTTPStatusCode()
	}
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		result.ErrorCode = apiErr.ErrorCode()
		result.ErrorFault = apiErr.ErrorFault().String()
		if apiErr.ErrorMessage() != "" {
			result.Message = truncateStatusText(apiErr.ErrorMessage(), defaultS3StatusMessageLength)
		}
	}
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		result.Status = WriteStatusDeferred
	case result.StatusCode == http.StatusPreconditionFailed || result.ErrorCode == "PreconditionFailed" || result.ErrorCode == "ConditionalRequestConflict":
		result.Status = WriteStatusDelivered
		if result.Message == "" {
			result.Message = "object already exists"
		}
	case result.StatusCode == http.StatusTooManyRequests || result.StatusCode >= 500 || isRetryableS3ErrorCode(result.ErrorCode):
		result.Status = WriteStatusDeferred
	case result.StatusCode == 0 && result.ErrorCode == "":
		result.Status = WriteStatusDeferred
	default:
		result.Status = WriteStatusFailed
	}
	return result
}

// s3ErrorClass names the kind of failure err is, from its type alone.
func s3ErrorClass(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	if _, ok := errors.AsType[smithy.APIError](err); ok {
		return "api"
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return "timeout"
	}
	if _, ok := errors.AsType[*smithyhttp.RequestSendError](err); ok {
		return "transport"
	}
	if _, ok := errors.AsType[net.Error](err); ok {
		return "transport"
	}
	return "other"
}

func isRetryableS3ErrorCode(code string) bool {
	switch code {
	case "SlowDown", "Throttling", "ThrottlingException", "RequestTimeout", "RequestTimeoutException", "InternalError", "ServiceUnavailable":
		return true
	default:
		return false
	}
}

// StatusOutcome is the delivery status reported in StatusEvent.
type StatusOutcome string

// Delivery status outcomes reported for observability.
const (
	StatusOutcomeAttempted StatusOutcome = "attempted"
	StatusOutcomeDelivered StatusOutcome = "delivered"
	StatusOutcomeDeferred  StatusOutcome = "deferred"
	StatusOutcomeFailed    StatusOutcome = "failed"
	StatusOutcomeExpired   StatusOutcome = "expired"
)

// StatusEvent is the observability record for one S3 delivery attempt:
// status, attempt count, storage identity, and error detail. Channel and
// CorrelationID join it to its worker and to the message's accepted event, and
// MessageRef identifies the message itself.
type StatusEvent struct {
	Channel        string        `json:"channel"`
	TaskID         string        `json:"task_id,omitempty"`
	TenantID       string        `json:"tenant_id,omitempty"`
	ListenerID     string        `json:"listener_id,omitempty"`
	MessageRef     string        `json:"message_ref,omitempty"`
	CorrelationID  string        `json:"correlation_id,omitempty"`
	Status         StatusOutcome `json:"status"`
	Attempt        uint64        `json:"attempt"`
	AcceptedAtUTC  int64         `json:"accepted_at_utc,omitempty"`
	OccurredAtUTC  int64         `json:"occurred_at_utc"`
	StorageRef     string        `json:"storage_ref,omitempty"`
	BucketName     string        `json:"bucket_name,omitempty"`
	ObjectKey      string        `json:"object_key,omitempty"`
	EndpointHost   string        `json:"endpoint_host,omitempty"`
	StatusCode     int           `json:"status_code,omitempty"`
	ErrorCode      string        `json:"error_code,omitempty"`
	Message        string        `json:"message,omitempty"`
	NextRetryAtUTC int64         `json:"next_retry_at_utc,omitempty"`
}

func (s *Service) emitStatus(ctx context.Context, d received, destination StorageDestination, status StatusOutcome, result WriteResult, nextRetryAt time.Time) {
	task, attempt := d.task, d.attempt
	if s == nil || task == nil || task.GetMetadata() == nil {
		return
	}
	metadata := task.GetMetadata()
	event := StatusEvent{
		Channel:       mailnotify.ChannelS3,
		TaskID:        metadata.GetTaskId(),
		TenantID:      metadata.GetTenantId(),
		ListenerID:    metadata.GetListenerId(),
		MessageRef:    metadata.GetMessageRef(),
		CorrelationID: metadata.GetAcceptedTaskId(),
		Status:        status,
		Attempt:       attempt,
		AcceptedAtUTC: metadata.GetAcceptedAtUtc(),
		OccurredAtUTC: time.Now().UTC().Unix(),
		StorageRef:    firstNonEmpty(destination.StorageRef, task.GetDestination().GetStorageRef()),
		BucketName:    firstNonEmpty(result.BucketName, destination.BucketName),
		ObjectKey:     firstNonEmpty(result.ObjectKey, task.GetDestination().GetObjectKey()),
		EndpointHost:  endpointHost(destination),
		StatusCode:    result.StatusCode,
		ErrorCode:     result.ErrorCode,
		Message:       truncateStatusText(result.Message, defaultS3StatusMessageLength),
	}
	if !nextRetryAt.IsZero() {
		event.NextRetryAtUTC = nextRetryAt.UTC().Unix()
	}
	payload, err := json.Marshal(event)
	if err != nil {
		telemetry.LoggerWithTrace(s.logger, ctx).DebugContext(ctx, "s3 egress status payload marshal failed", "task_id", metadata.GetTaskId(), "status", status, "err", err)
		return
	}
	if s.notifications != nil {
		if err := s.notifications.PublishAttempt(ctx, mailnotify.Attempt{
			TenantID: metadata.GetTenantId(), ListenerID: metadata.GetListenerId(), TaskID: metadata.GetTaskId(),
			Number: attempt, Status: string(status),
		}, payload); err != nil {
			telemetry.LoggerWithTrace(s.logger, ctx).WarnContext(ctx, "s3 egress client notification publish failed", "task_id", metadata.GetTaskId(), "status", status, "err", err)
		}
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func truncateStatusText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return value[:limit]
}

type s3Metrics struct {
	outcomes           otelmetric.Int64Counter
	uploadLatency      otelmetric.Float64Histogram
	retryDelay         otelmetric.Float64Histogram
	processingDuration otelmetric.Float64Histogram
	queueAge           otelmetric.Float64Histogram
}

func newS3Metrics(meter otelmetric.Meter) (s3Metrics, error) {
	outcomes, err := meter.Int64Counter(
		"corbie.s3_egress.outcomes",
		otelmetric.WithDescription("Count of s3 egress delivery outcomes."),
	)
	if err != nil {
		return s3Metrics{}, fmt.Errorf("create s3 outcome counter: %w", err)
	}
	uploadLatency, err := meter.Float64Histogram(
		"corbie.s3_egress.upload_duration",
		otelmetric.WithDescription("S3 egress upload durations in seconds."),
		otelmetric.WithUnit("s"), telemetry.SlowDuration(),
	)
	if err != nil {
		return s3Metrics{}, fmt.Errorf("create s3 upload duration histogram: %w", err)
	}
	retryDelay, err := meter.Float64Histogram(
		"corbie.s3_egress.retry_delay",
		otelmetric.WithDescription("S3 egress retry delays in seconds."),
		otelmetric.WithUnit("s"), telemetry.Age(),
	)
	if err != nil {
		return s3Metrics{}, fmt.Errorf("create s3 retry delay histogram: %w", err)
	}
	processingDuration, err := meter.Float64Histogram(
		"corbie.s3_egress.processing_duration",
		otelmetric.WithDescription("S3 egress message processing duration in seconds."),
		otelmetric.WithUnit("s"), telemetry.SlowDuration(),
	)
	if err != nil {
		return s3Metrics{}, fmt.Errorf("create s3 processing duration histogram: %w", err)
	}
	queueAge, err := meter.Float64Histogram(
		"corbie.s3_egress.queue_age",
		otelmetric.WithDescription("S3 egress task age when processing starts."),
		otelmetric.WithUnit("s"), telemetry.Age(),
	)
	if err != nil {
		return s3Metrics{}, fmt.Errorf("create s3 queue age histogram: %w", err)
	}
	return s3Metrics{outcomes: outcomes, uploadLatency: uploadLatency, retryDelay: retryDelay, processingDuration: processingDuration, queueAge: queueAge}, nil
}

func (m s3Metrics) recordOutcome(ctx context.Context, outcome string, statusCode int) {
	if m.outcomes == nil {
		return
	}
	m.outcomes.Add(ctx, 1, otelmetric.WithAttributes(
		attribute.String("outcome", outcome),
		attribute.Int("status_code", statusCode),
	))
}

func (m s3Metrics) recordUploadDuration(ctx context.Context, duration time.Duration) {
	if m.uploadLatency == nil {
		return
	}
	m.uploadLatency.Record(ctx, duration.Seconds())
}

func (m s3Metrics) recordRetryDelay(ctx context.Context, delay time.Duration) {
	if m.retryDelay == nil {
		return
	}
	m.retryDelay.Record(ctx, delay.Seconds())
}

func (m s3Metrics) recordProcessing(ctx context.Context, outcome string, duration time.Duration) {
	if m.processingDuration != nil {
		m.processingDuration.Record(ctx, duration.Seconds(), otelmetric.WithAttributes(attribute.String("outcome", outcome)))
	}
}

func (m s3Metrics) recordQueueAge(ctx context.Context, acceptedAt time.Time) {
	if m.queueAge == nil || acceptedAt.IsZero() || acceptedAt.Unix() <= 0 {
		return
	}
	age := max(time.Since(acceptedAt), 0)
	m.queueAge.Record(ctx, age.Seconds())
}

var _ ObjectWriter = AWSObjectWriter{}
var _ HTTPDoer = (*http.Client)(nil)
