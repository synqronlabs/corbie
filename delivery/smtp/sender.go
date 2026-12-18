// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/mail/mailaddr"
	"corbie.sh/store/spool"
	"corbie.sh/telemetry"
)

// HoldReader returns a workspace's holds, or nil when it has none.
type HoldReader interface {
	Holds(ctx context.Context, tenantID string) (*events.TenantHolds, error)
}

// SuppressionReader looks up a recipient on the global and the workspace's suppression lists. It
// returns SUPPRESSION_CAUSE_UNSPECIFIED when the recipient is on neither, and otherwise the list,
// the reason stored with the suppression, and how many feedback signals recorded it.
type SuppressionReader interface {
	Lookup(ctx context.Context, tenantID uuid.UUID, canonicalRecipient string) (events.SuppressionCause, string, uint64, error)
}

// MessageReader reads a stored message, checking its size and digest. *spool.Spool implements it.
type MessageReader interface {
	Get(ctx context.Context, key string, w io.Writer) (spool.Object, error)
}

// inProgressInterval is how often a delivery tells NATS it still holds its task. It is well inside
// the pool consumer's acknowledgement wait.
const inProgressInterval = 30 * time.Second

// lookupRetry is the least wait before retrying a task whose check could not be made.
const lookupRetry = time.Minute

// SenderConfig configures a Sender.
type SenderConfig struct {
	// AgentID names the sender in its outcomes: an edge agent's ID.
	AgentID string
	// OutcomeSubject is the subject its outcomes are published to.
	OutcomeSubject string
	// ScratchDir holds each task's message while it is sent. On an edge agent it is on the
	// encrypted data directory, like everything the agent stores.
	ScratchDir string
	Logger     *slog.Logger
	// Clock returns the time; nil is time.Now. Tests fix it.
	Clock func() time.Time
}

// Source is where one delivery is sent from, held until the delivery ends: an edge agent's
// reserved IP, or none for a smarthost.
type Source interface {
	DeliverySource() DeliverySource
	// Release ends the delivery. refund is set when the attempt spent nothing of the source's
	// warmup cap: no remote server answered it, or it went to a workspace smarthost, which
	// judges the relay's credentials and not the sending IP.
	Release(refund bool)
}

// Sender handles the tasks a sender fetches: an edge agent's or relay's. It checks a task, reads
// its message from SPOOL, delivers it, publishes the attempt's outcome, and then acknowledges the
// task, or negatively acknowledges it with its retry delay. It is safe for concurrent use.
type Sender struct {
	cfg         SenderConfig
	transport   Transport
	retrier     *Retrier
	holds       HoldReader
	suppression SuppressionReader
	messages    MessageReader
	outcomes    messaging.Publisher
	observer    DeliveryObserver
	logger      *slog.Logger
	now         func() time.Time
}

// DeliveryObservation is one finished task: its result, how long it took, and how long it waited
// in the queue. An observer records it as metrics and spans; the sender itself is transport-only.
type DeliveryObservation struct {
	PoolID  string
	TaskID  string
	Attempt uint32
	// Outcome is the task's outcome, such as "delivered" or "suppressed". It differs from
	// Result.Status when no attempt was made: a suppressed task has no transport status.
	Outcome    string
	Result     DeliveryResult
	Duration   time.Duration
	QueueAge   time.Duration
	RetryDelay time.Duration
}

// DeliveryObserver is told about every finished task.
type DeliveryObserver interface {
	ObserveDelivery(ctx context.Context, observation DeliveryObservation)
}

// SenderDeps are what a Sender reads and sends through.
type SenderDeps struct {
	Transport   Transport
	Retrier     *Retrier
	Holds       HoldReader
	Suppression SuppressionReader
	Messages    MessageReader
	Outcomes    messaging.Publisher
	Observer    DeliveryObserver
}

// NewSender returns a Sender.
func NewSender(cfg SenderConfig, deps SenderDeps) (*Sender, error) {
	if cfg.AgentID == "" || cfg.OutcomeSubject == "" || cfg.ScratchDir == "" {
		return nil, errors.New("smtp: a sender needs its agent ID, its outcome subject, and a scratch directory")
	}
	if deps.Transport == nil || deps.Retrier == nil || deps.Holds == nil || deps.Suppression == nil || deps.Messages == nil || deps.Outcomes == nil {
		return nil, errors.New("smtp: a sender needs a transport, a retrier, holds, suppression, the spool, and an outcome publisher")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := cfg.Clock
	if now == nil {
		now = time.Now
	}
	return &Sender{
		cfg: cfg, transport: deps.Transport, retrier: deps.Retrier, holds: deps.Holds, suppression: deps.Suppression,
		messages: deps.Messages, outcomes: deps.Outcomes, observer: deps.Observer, logger: logger, now: now,
	}, nil
}

// run is one fetched task being handled.
type run struct {
	msg       jetstream.Msg
	task      *events.SmtpEgressTask
	poolID    string
	attempt   uint32
	source    Source
	rendered  []byte
	startedAt time.Time
	logger    *slog.Logger
}

// verdict is what an attempt came to: its outcome's result, the delivery core's result when it
// started delivery, and for a deferral how long the task waits.
type verdict struct {
	result        events.DeliveryResult
	delivery      DeliveryResult
	cause         events.SuppressionCause
	feedbackCount uint64
	delay         time.Duration
	attempted     bool
}

// deliveryOutcome names a task outcome for telemetry: DELIVERY_RESULT_SUPPRESSED is "suppressed".
func deliveryOutcome(result events.DeliveryResult) string {
	return strings.ToLower(strings.TrimPrefix(result.String(), "DELIVERY_RESULT_"))
}

func terminal(result events.DeliveryResult, delivery DeliveryResult) verdict {
	return verdict{result: result, delivery: delivery}
}

// Handle delivers one task of the pool (empty for relay) from source, publishes its outcome, and
// then acknowledges the task, or negatively acknowledges it with its retry delay. It releases the
// source, with a refund when no remote server answered or the task went to a smarthost relay: a
// relay task waits for the source like any other, but does not count against its daily cap.
func (d *Sender) Handle(ctx context.Context, poolID string, source Source, msg jetstream.Msg) {
	reachedRemote, relay := false, false
	defer func() { source.Release(!reachedRemote || relay) }()
	logger := telemetry.LoggerWithTrace(d.logger, ctx)
	var task events.SmtpEgressTask
	if err := proto.Unmarshal(msg.Data(), &task); err != nil {
		logger.ErrorContext(ctx, "smtp sender task decode failed", "subject", msg.Subject(), "err", err)
		_ = messaging.Term(ctx, logger, msg)
		return
	}
	relay = task.GetDeliveryTarget().GetSmarthostRelay() != nil
	r := &run{msg: msg, task: &task, poolID: poolID, attempt: 1, source: source, startedAt: d.now().UTC(),
		logger: logger.With("task_id", task.GetMetadata().GetTaskId(), "pool_id", poolID)}
	if metadata, err := msg.Metadata(); err == nil && metadata.NumDelivered > 0 {
		r.attempt = uint32(min(metadata.NumDelivered, uint64(^uint32(0)))) // #nosec G115 -- clamped
	}
	v := d.decide(ctx, r)
	reachedRemote = v.delivery.ReachedRemote()
	d.finish(ctx, r, v)
}

// decide runs the task's checks in order, then delivers it.
func (d *Sender) decide(ctx context.Context, r *run) verdict {
	now := d.now().UTC()
	if v, done := d.checkTask(r, now); done {
		return v
	}
	if v, done := d.checkHolds(ctx, r, now); done {
		return v
	}
	if v, done := d.checkSuppression(ctx, r, now); done {
		return v
	}
	body, v, done := d.readMessage(ctx, r, now)
	if done {
		return v
	}
	defer func() {
		_ = body.Close()
		_ = os.Remove(body.Name())
	}()
	return d.deliver(ctx, r, body)
}

// checkTask ends a task that is invalid or past its lifetime.
func (d *Sender) checkTask(r *run, now time.Time) (verdict, bool) {
	err := ValidateTask(r.task, now)
	switch {
	case err == nil:
		return verdict{}, false
	case errors.Is(err, ErrTaskExpired):
		r.logger.Warn("smtp sender task expired")
		return expired(), true
	default:
		r.logger.Error("smtp sender task invalid", "err", err)
		return terminal(events.DeliveryResult_DELIVERY_RESULT_FAILED,
			DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonInvalidTask, Message: err.Error()}), true
	}
}

// expired is the verdict of a task past its lifetime: a terminal failure, 5.4.7.
func expired() verdict {
	return terminal(events.DeliveryResult_DELIVERY_RESULT_EXPIRED, DeliveryResult{
		Status: DeliveryStatusFailed, EnhancedCode: "5.4.7", Reason: ReasonTaskExpired, Message: "forwarding delivery time expired",
	})
}

// checkHolds acknowledges a held workspace's task as suppressed, with the hold as its cause. It is
// not sent and not retried (docs/design/delivery.md, "Edge agents"). Holds that cannot be
// read defer the task.
func (d *Sender) checkHolds(ctx context.Context, r *run, now time.Time) (verdict, bool) {
	holds, err := d.holds.Holds(ctx, r.task.GetMetadata().GetTenantId())
	if err != nil {
		r.logger.WarnContext(ctx, "smtp sender holds lookup failed", "err", err)
		return d.deferLocal(r, "holds lookup failed", now), true
	}
	switch {
	case holds.GetAccess():
		r.logger.Warn("smtp sender task suppressed by an access hold")
		return verdict{result: events.DeliveryResult_DELIVERY_RESULT_SUPPRESSED, cause: events.SuppressionCause_SUPPRESSION_CAUSE_ACCESS_HOLD,
			delivery: DeliveryResult{Reason: ReasonAccessHold, Message: "workspace access hold"}}, true
	case holds.GetOutbound():
		r.logger.Warn("smtp sender task suppressed by an outbound hold")
		return verdict{result: events.DeliveryResult_DELIVERY_RESULT_SUPPRESSED, cause: events.SuppressionCause_SUPPRESSION_CAUSE_OUTBOUND_HOLD,
			delivery: DeliveryResult{Reason: ReasonOutboundHold, Message: "workspace outbound hold"}}, true
	}
	return verdict{}, false
}

// checkSuppression looks the recipient up before every attempt: accept checked it at acceptance,
// and this closes the window in which it was suppressed while the task waited or after it was
// accepted. Mail Corbie returns to a sender (SRS returns, local DSNs) is never suppressed.
func (d *Sender) checkSuppression(ctx context.Context, r *run, now time.Time) (verdict, bool) {
	action := r.task.GetMetadata().GetRoutingDecision().GetTerminalAction()
	if action == events.TerminalActionType_TERMINAL_ACTION_TYPE_SRS_RETURN || action == events.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN {
		return verdict{}, false
	}
	tenantID, err := uuid.Parse(r.task.GetMetadata().GetTenantId())
	if err != nil {
		return d.invalid(r, fmt.Errorf("parse tenant id: %w", err)), true
	}
	recipients := r.task.GetPayload().GetEnvelope().GetRcptTo()
	if len(recipients) != 1 {
		return verdict{}, false
	}
	mailbox, err := mailaddr.ParseEnvelope(recipients[0].GetAddress())
	if err != nil || mailaddr.CanonicalString(mailbox) == "" {
		return d.invalid(r, fmt.Errorf("parse recipient: %w", err)), true
	}
	cause, reason, feedbackCount, err := d.suppression.Lookup(ctx, tenantID, mailaddr.CanonicalString(mailbox))
	if err != nil {
		r.logger.WarnContext(ctx, "smtp sender suppression lookup failed", "err", err)
		return d.deferLocal(r, "suppression lookup failed", now), true
	}
	if cause == events.SuppressionCause_SUPPRESSION_CAUSE_UNSPECIFIED {
		return verdict{}, false
	}
	r.logger.InfoContext(ctx, "smtp sender recipient suppressed", "cause", cause.String())
	return verdict{result: events.DeliveryResult_DELIVERY_RESULT_SUPPRESSED, cause: cause, feedbackCount: feedbackCount,
		delivery: DeliveryResult{Reason: ReasonRecipientSuppressed, Message: reason}}, true
}

func (d *Sender) invalid(r *run, err error) verdict {
	r.logger.Error("smtp sender task invalid", "err", err)
	return terminal(events.DeliveryResult_DELIVERY_RESULT_FAILED,
		DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonInvalidTask, Message: err.Error()})
}

// deferLocal defers a task whose own check failed, before anything was sent.
func (d *Sender) deferLocal(r *run, message string, now time.Time) verdict {
	return verdict{
		result:   events.DeliveryResult_DELIVERY_RESULT_DEFERRED,
		delivery: DeliveryResult{Status: DeliveryStatusDeferred, Reason: ReasonLocalFailure, Message: message},
		delay:    d.retrier.Delay(r.task, uint64(r.attempt), lookupRetry, now),
	}
}

// readMessage reads the task's stored message to a scratch file, checking it against the size and
// digest the task carries, and hashes what will be sent: the header block, then the object. A
// message that is gone or corrupt is a terminal failure; a spool that cannot be read now, a
// deferral.
func (d *Sender) readMessage(ctx context.Context, r *run, now time.Time) (*os.File, verdict, bool) {
	file, err := os.CreateTemp(d.cfg.ScratchDir, "task-*.eml")
	if err != nil {
		r.logger.ErrorContext(ctx, "smtp sender scratch file failed", "err", err)
		return nil, d.deferLocal(r, "scratch file unavailable", now), true
	}
	discard := func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}
	rendered := sha256.New()
	_, _ = rendered.Write(r.task.GetHeaderBlock())
	payload := r.task.GetPayload()
	object, err := d.messages.Get(ctx, payload.GetSpoolKey(), io.MultiWriter(file, rendered))
	if err == nil && (object.Size != payload.GetSizeBytes() || !bytes.Equal(object.SHA256, payload.GetSha256())) {
		err = fmt.Errorf("%w: the stored message does not match the task", jetstream.ErrDigestMismatch)
	}
	if err != nil {
		discard()
		if errors.Is(err, spool.ErrNotFound) || errors.Is(err, jetstream.ErrDigestMismatch) {
			r.logger.ErrorContext(ctx, "smtp sender stored message unreadable", "err", err)
			return nil, terminal(events.DeliveryResult_DELIVERY_RESULT_FAILED,
				DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonUnreadableMessage, Message: err.Error()}), true
		}
		r.logger.WarnContext(ctx, "smtp sender spool read failed", "err", err)
		return nil, d.deferLocal(r, "spool read failed", now), true
	}
	r.rendered = rendered.Sum(nil)
	return file, verdict{}, false
}

// deliver sends the message from the reserved IP, telling NATS the task is still held while it
// does.
func (d *Sender) deliver(ctx context.Context, r *run, body *os.File) verdict {
	now := d.now().UTC()
	headers := string(r.task.GetHeaderBlock())
	envelope, err := RavenEnvelope(r.task, now, r.task.GetPayload().GetSizeBytes()+int64(len(headers)))
	if errors.Is(err, ErrTaskExpired) {
		return expired()
	}
	if err != nil {
		return d.invalid(r, fmt.Errorf("map envelope: %w", err))
	}
	stop := keepInProgress(r.msg)
	result := d.transport.Deliver(ctx, r.task, Message{Envelope: envelope, Headers: headers, Body: body}, r.source.DeliverySource())
	stop()
	v := verdict{result: ResultOf(result.Status), delivery: result, attempted: true}
	if result.Status != DeliveryStatusDelivered && result.Status != DeliveryStatusFailed {
		v.delay = d.retrier.Delay(r.task, uint64(r.attempt), FailureBackoff(result), d.now().UTC())
	}
	r.logger.InfoContext(ctx, "smtp sender delivery attempt", "status", result.Status, "reason", DominantReason(result),
		"remote_host_hash", telemetry.HashLogValue(result.RemoteHost), "smtp_code", result.SMTPCode, "delay", v.delay)
	return v
}

// keepInProgress sends in-progress acknowledgements for msg until the returned function is called.
func keepInProgress(msg jetstream.Msg) func() {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(inProgressInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				_ = msg.InProgress()
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

// finish publishes the attempt's outcome, then acknowledges the task. The outcome is published
// first and retried until it is stored, so a task is never acknowledged without one; if the sender
// stops first, the task stays unacknowledged and is delivered again.
func (d *Sender) finish(ctx context.Context, r *run, v verdict) {
	now := d.now().UTC()
	if d.observer != nil {
		d.observer.ObserveDelivery(ctx, DeliveryObservation{
			PoolID: r.poolID, TaskID: r.task.GetMetadata().GetTaskId(), Attempt: r.attempt,
			Outcome: deliveryOutcome(v.result), Result: v.delivery, Duration: now.Sub(r.startedAt), QueueAge: taskQueueAge(r.task, now), RetryDelay: v.delay,
		})
	}
	attempt := Attempt{Task: r.task, Number: r.attempt, OccurredAt: d.now().UTC(), AgentID: d.cfg.AgentID,
		PoolID: r.poolID, RenderedSHA256: r.rendered}
	if v.attempted {
		attempt.SourceIP = r.source.DeliverySource().PublicAddress
	}
	outcome := NewOutcome(attempt, v.result, v.delivery)
	outcome.Attempted = v.attempted
	outcome.SuppressionCause = v.cause
	outcome.SuppressionFeedbackCount = v.feedbackCount
	if v.result == events.DeliveryResult_DELIVERY_RESULT_DEFERRED {
		outcome.NextAttemptAtUnixMs = d.now().Add(v.delay).UnixMilli()
	}
	if err := d.publishOutcome(ctx, r.msg, outcome); err != nil {
		r.logger.WarnContext(ctx, "smtp sender outcome publish stopped; the task will be delivered again", "err", err)
		return
	}
	if v.result == events.DeliveryResult_DELIVERY_RESULT_DEFERRED {
		_ = messaging.NakWithDelay(ctx, r.logger, r.msg, v.delay)
		return
	}
	_ = messaging.Ack(ctx, r.logger, r.msg)
}

// taskQueueAge is how long a task waited between its acceptance and this attempt. The older
// seconds field is the fallback for a task produced before the millisecond field existed.
func taskQueueAge(task *events.SmtpEgressTask, now time.Time) time.Duration {
	originated := task.GetMetadata().GetTaskOriginatedAtUnixMs()
	if originated == 0 {
		originated = task.GetMetadata().GetAcceptedAtUtc() * 1000
	}
	if originated == 0 {
		return 0
	}
	age := now.Sub(time.UnixMilli(originated))
	if age < 0 {
		return 0
	}
	return age
}

// publishRetry is how long a failed outcome publication waits before it is tried again.
const publishRetry = time.Second

// publishOutcome publishes outcome until OUTCOMES stores it or ctx ends, keeping the task held
// meanwhile. The outcome ID is the message ID, so a retried publication is stored once.
func (d *Sender) publishOutcome(ctx context.Context, msg jetstream.Msg, outcome *events.DeliveryOutcome) error {
	subject := d.cfg.OutcomeSubject
	for {
		err := d.outcomes.Publish(ctx, subject, outcome, messaging.WithMessageID(outcome.GetOutcomeId()))
		if err == nil || messaging.IsDuplicateMessageConflict(err) {
			return nil
		}
		_ = msg.InProgress()
		timer := time.NewTimer(publishRetry)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("publish outcome: %w: %w", err, ctx.Err())
		case <-timer.C:
		}
	}
}
