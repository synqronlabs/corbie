// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"uuid"

	"github.com/jackc/pgx/v5"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	events "corbie.sh/api/proto/gen/corbie/v1"
	mailledger "corbie.sh/ledger"
	"corbie.sh/mail/smtputf8"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// prepareTasks turns every accepted context into its egress tasks.
func (d *dataRun) prepareTasks(ctx context.Context) error {
	s := d.s
	d.taskCountsByListener = make(map[uuid.UUID]int)
	d.egressTasks = make([]egressPublishTask, 0, len(d.contexts)*2)
	d.notificationInputs = make([]mtaTaskInput, 0, len(d.contexts))
	for _, recipientContext := range d.contexts {
		if err := d.prepareContext(ctx, recipientContext); err != nil {
			return err
		}
	}
	kept, withheld, err := s.withholdOutbound(ctx, d.egressTasks)
	if err != nil {
		d.commandReason = "tenant_hold_check_failed"
		d.failureCause = err
		recordSpanError(d.span, err)
		return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to verify tenant state"}
	}
	d.egressTasks, d.withheldTasks = kept, withheld
	reservation, err := s.reserveMessageAndTasks(ctx, d.taskCountsByListener)
	if err != nil {
		d.commandReason = rateLimitReason(err, "rate_limited")
		d.failureCause = err
		recordSpanError(d.span, err)
		return smtpRateLimitCommandError(err)
	}
	d.messageReservation = reservation
	return nil
}

// prepareContext is one recipient context's contribution to the tasks.
func (d *dataRun) prepareContext(ctx context.Context, recipientContext recipientContext) error {
	s := d.s
	d.span.SetAttributes(recipientContext.decision.traceAttributes()...)
	outcome, err := recipientContext.decision.outcome(len(d.contexts))
	if err != nil {
		d.commandReason = "routing_action_not_implemented"
		d.failureCause = fmt.Errorf("routing action %q: %w", recipientContext.decision.TerminalAction, err)
		d.failureFields = mtaRecipientFailureFields(recipientContext, "routing_terminal_action", recipientContext.decision.TerminalAction)
		recordSpanError(d.span, d.failureCause)
		return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "smtp mta routing action not implemented"}
	}
	s.metrics.recordContextOutcome(ctx, outcome.disposition, recipientContext.decision.TerminalAction, recipientContext.decision.UsedListenerDefault)
	if outcome.smtpError != nil {
		d.commandReason = "routing_reject"
		recordSpanError(d.span, outcome.smtpError)
		return outcome.smtpError
	}
	effectiveRecipient := recipientContext.recipient
	if address := strings.TrimSpace(recipientContext.decision.RecipientAddress); address != "" {
		effectiveRecipient.address = address
	}
	acceptedTaskID := ""
	if outcome.disposition != "suppressed" {
		terminalActionType, terminalActionErr := terminalActionTypeForDecision(recipientContext.decision)
		if terminalActionErr != nil {
			d.commandReason = "terminal_action_resolution_failed"
			d.failureCause = terminalActionErr
			d.failureFields = mtaRecipientFailureFields(recipientContext)
			recordSpanError(d.span, terminalActionErr)
			return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to queue message tasks"}
		}
		acceptedTaskID, err = d.acceptedNotification(recipientContext, effectiveRecipient, terminalActionType)
		if err != nil {
			return err
		}
		if err := d.addSideEffectTasks(recipientContext, effectiveRecipient, terminalActionType, acceptedTaskID); err != nil {
			return err
		}
	}
	if outcome.disposition == "dropped" || outcome.disposition == "suppressed" {
		d.suppressedContexts++
		return nil
	}
	if outcome.autoReply {
		return d.addAutoReply(ctx, recipientContext, acceptedTaskID)
	}
	if outcome.smtpDelivery != nil {
		if err := d.authorizeRelayPool(ctx, recipientContext, outcome.smtpDelivery); err != nil {
			return err
		}
		return d.addRelay(recipientContext, effectiveRecipient, acceptedTaskID, outcome.smtpDelivery)
	}
	return nil
}

// authorizeRelayPool checks, when a relay names a dedicated pool, that the pool is active and leased
// to the recipient's workspace, as submission does before it publishes. Publishing the script
// checked the lease, but a pool can stop being active after that. A refusal defers the message.
func (d *dataRun) authorizeRelayPool(ctx context.Context, recipientContext recipientContext, delivery *smtpDelivery) error {
	if delivery.poolID == "" {
		return nil
	}
	err := d.s.authorizeDedicatedPool(ctx, recipientContext.recipient.route.TenantID, delivery.poolID)
	if err == nil {
		return nil
	}
	d.commandReason = "dedicated_pool_unauthorized"
	d.failureCause = err
	d.failureFields = mtaRecipientFailureFields(recipientContext)
	recordSpanError(d.span, err)
	return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to queue message tasks"}
}

// authorizeDedicatedPool returns an error unless the pool is active and the tenant leases it.
func (s *session) authorizeDedicatedPool(ctx context.Context, tenantID uuid.UUID, rawPoolID string) error {
	poolID, err := uuid.Parse(rawPoolID)
	if err != nil {
		return fmt.Errorf("parse dedicated pool id %q: %w", rawPoolID, err)
	}
	authorizer, ok := s.routes.(ipPoolAuthorizer)
	if !ok {
		return errors.New("smtp mta: the store cannot authorize pool delivery")
	}
	authorization, err := authorizer.GetIPPoolDeliveryAuthorization(ctx, db.GetIPPoolDeliveryAuthorizationParams{TenantID: tenantID, PoolID: poolID})
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("dedicated pool %s does not exist", poolID)
	}
	if err != nil {
		return fmt.Errorf("authorize dedicated pool %s: %w", poolID, err)
	}
	if !authorization.TenantOwnsPool {
		return fmt.Errorf("dedicated pool %s is not leased to tenant %s", poolID, tenantID)
	}
	if authorization.Status != "active" {
		return fmt.Errorf("dedicated pool %s is %s, not active", poolID, authorization.Status)
	}
	return nil
}

// acceptedNotification records the accepted event's context when the message
// will be queued for it.
func (d *dataRun) acceptedNotification(recipientContext recipientContext, effectiveRecipient acceptedRecipient, terminalAction events.TerminalActionType) (string, error) {
	s := d.s
	notificationInput := mtaTaskInput{
		acceptedAt: d.acceptedAt, scratchDir: s.scratchRoot(),
		sessionID: s.sessionID, sourceMessageID: d.sourceMessageID, transactionRef: d.transactionRef,
		messagePath: d.messagePath, originalHeaders: d.parsedHeaders, arcSealContext: d.forwardArcSealContext,
		authenticationResultsHeader: d.authenticationResultsHeader,
		mailFrom:                    s.mailFrom, recipient: effectiveRecipient, listener: recipientContext.listener,
		bodyType:     s.bodyType,
		requiresUTF8: smtputf8.Requires(s.mailFrom, []string{effectiveRecipient.address}, d.parsedHeaders.ToRaw()),
		requireTLS:   s.requireTLS, deliveryBy: s.deliveryBy, dsnReturn: s.dsnReturn,
		dsnEnvelopeID: s.dsnEnvelopeID, dsnAuthorization: d.dsnAuthorization,
		routingDecision: recipientContext.decision, terminalAction: terminalAction,
		verdicts: recipientContext.verdicts, copies: d.copies,
	}
	acceptedTaskID := notificationInput.acceptedEventTaskID()
	notificationInput.acceptedTaskID = acceptedTaskID
	d.notificationInputs = append(d.notificationInputs, notificationInput)
	if s.notifications.Builder == nil {
		return acceptedTaskID, nil
	}
	prepared, err := notificationInput.prepareCopy()
	if err != nil {
		d.commandReason = "message_copy_failed"
		d.failureCause = err
		d.failureFields = mtaRecipientFailureFields(recipientContext)
		recordSpanError(d.span, err)
		return "", &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to process message"}
	}
	prepared.linked = true
	return acceptedTaskID, nil
}

// addSideEffectTasks builds the forward and S3 copies the decision names.
func (d *dataRun) addSideEffectTasks(recipientContext recipientContext, effectiveRecipient acceptedRecipient, terminalAction events.TerminalActionType, acceptedTaskID string) error {
	sideEffectTasks, err := buildMTASideEffectTasks(d.taskInput(recipientContext, effectiveRecipient, terminalAction, acceptedTaskID), recipientContext.decision.SideEffects)
	if err != nil {
		d.commandReason = "side_effect_build_failed"
		d.failureCause = err
		d.failureFields = mtaRecipientFailureFields(recipientContext)
		recordSpanError(d.span, err)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      queueFailureMessage(d.forwardTaskCount+d.s3TaskCount, d.relayTaskCount, d.autoReplyTaskCount, true),
		}
	}
	for _, task := range sideEffectTasks {
		switch {
		case task.smtpDelivery != nil && task.smtpDelivery.terminalActionType == events.TerminalActionType_TERMINAL_ACTION_TYPE_SMTP_FORWARD:
			d.forwardTaskCount++
		case task.subject == s3EgressSubject:
			d.s3TaskCount++
		}
	}
	d.egressTasks = append(d.egressTasks, sideEffectTasks...)
	d.taskCountsByListener[recipientContext.listener.ID] += len(sideEffectTasks)
	return nil
}

// addAutoReply builds the auto reply, applies its rate limit, and appends it.
func (d *dataRun) addAutoReply(ctx context.Context, recipientContext recipientContext, acceptedTaskID string) error {
	s := d.s
	taskResult, err := buildAutoReplyPublishTask(ctx, s.routes, mtaTaskInput{
		acceptedAt:      d.acceptedAt,
		scratchDir:      s.scratchRoot(),
		sessionID:       s.sessionID,
		sourceMessageID: d.sourceMessageID,
		transactionRef:  d.transactionRef,
		mailFrom:        s.mailFrom,
		recipient:       recipientContext.recipient,
		listener:        recipientContext.listener,
		routingDecision: recipientContext.decision,
		terminalAction:  events.TerminalActionType_TERMINAL_ACTION_TYPE_AUTO_REPLY,
		acceptedTaskID:  acceptedTaskID,
		copies:          d.copies,
	}, d.parsedHeaders, s.mailFrom, recipientContext.recipient)
	if err != nil {
		d.commandReason = "auto_reply_build_failed"
		d.failureCause = err
		d.failureFields = mtaRecipientFailureFields(recipientContext)
		recordSpanError(d.span, err)
		return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to queue auto reply"}
	}
	if taskResult.suppressionReason != "" {
		d.suppressedContexts++
		s.metrics.recordAutoReplySuppression(ctx, taskResult.suppressionReason)
		d.logSuppressedAutoReply(recipientContext, taskResult.suppressionReason)
		return nil
	}
	reservation, err := s.reserveAutoReplyRateLimit(ctx, recipientContext.recipient.route.TenantID, taskResult)
	if err != nil {
		d.copies.discard(taskResult.task.message.GetPayload().GetSpoolKey())
		if errors.Is(err, errRateLimited) {
			d.suppressedContexts++
			s.metrics.recordAutoReplySuppression(ctx, "rate_limited")
			d.logSuppressedAutoReply(recipientContext, "rate_limited")
			return nil
		}
		d.commandReason = "auto_reply_rate_limit_failed"
		d.failureCause = err
		d.failureFields = mtaRecipientFailureFields(recipientContext)
		recordSpanError(d.span, err)
		return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 7, 0}, Message: "unable to apply auto reply policy"}
	}
	if reservation != nil {
		d.autoReplyReservations = append(d.autoReplyReservations, reservation)
	}
	d.egressTasks = append(d.egressTasks, taskResult.task)
	d.taskCountsByListener[recipientContext.listener.ID]++
	d.autoReplyTaskCount++
	return nil
}

// addRelay builds the SMTP relay task.
func (d *dataRun) addRelay(recipientContext recipientContext, effectiveRecipient acceptedRecipient, acceptedTaskID string, delivery *smtpDelivery) error {
	s := d.s
	task, err := buildSMTPRelayTask(mtaSMTPRelayTaskInput{
		acceptedAt:                  d.acceptedAt,
		scratchDir:                  s.scratchRoot(),
		sessionID:                   s.sessionID,
		sourceMessageID:             d.sourceMessageID,
		transactionRef:              d.transactionRef,
		messagePath:                 d.messagePath,
		originalHeaders:             d.parsedHeaders,
		arcSealContext:              d.forwardArcSealContext,
		authenticationResultsHeader: d.authenticationResultsHeader,
		mailFrom:                    s.mailFrom,
		recipient:                   effectiveRecipient,
		listener:                    recipientContext.listener,
		bodyType:                    s.bodyType,
		requiresUTF8:                smtputf8.Requires(s.mailFrom, []string{effectiveRecipient.address}, d.parsedHeaders.ToRaw()),
		requireTLS:                  s.requireTLS,
		deliveryBy:                  s.deliveryBy,
		dsnReturn:                   s.dsnReturn,
		dsnEnvelopeID:               s.dsnEnvelopeID,
		dsnAuthorization:            d.dsnAuthorization,
		routingDecision:             recipientContext.decision,
		terminalAction:              events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY,
		acceptedTaskID:              acceptedTaskID,
		copies:                      d.copies,
		delivery:                    delivery,
	})
	if err != nil {
		d.commandReason = "smtp_relay_task_build_failed"
		d.failureCause = err
		d.failureFields = mtaRecipientFailureFields(recipientContext)
		recordSpanError(d.span, err)
		return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to queue message for relay"}
	}
	d.egressTasks = append(d.egressTasks, newSMTPPublishTask(task, delivery, recipientContext.listener.StreamType))
	d.taskCountsByListener[recipientContext.listener.ID]++
	d.relayTaskCount++
	return nil
}

// taskInput is the shared task input for a context's side effects.
func (d *dataRun) taskInput(recipientContext recipientContext, effectiveRecipient acceptedRecipient, terminalAction events.TerminalActionType, acceptedTaskID string) mtaTaskInput {
	s := d.s
	return mtaTaskInput{
		acceptedAt:                  d.acceptedAt,
		scratchDir:                  s.scratchRoot(),
		sessionID:                   s.sessionID,
		sourceMessageID:             d.sourceMessageID,
		transactionRef:              d.transactionRef,
		messagePath:                 d.messagePath,
		originalHeaders:             d.parsedHeaders,
		arcSealContext:              d.forwardArcSealContext,
		authenticationResultsHeader: d.authenticationResultsHeader,
		mailFrom:                    s.mailFrom,
		recipient:                   effectiveRecipient,
		listener:                    recipientContext.listener,
		bodyType:                    s.bodyType,
		requiresUTF8:                smtputf8.Requires(s.mailFrom, []string{effectiveRecipient.address}, d.parsedHeaders.ToRaw()),
		requireTLS:                  s.requireTLS,
		deliveryBy:                  s.deliveryBy,
		dsnReturn:                   s.dsnReturn,
		dsnEnvelopeID:               s.dsnEnvelopeID,
		dsnAuthorization:            d.dsnAuthorization,
		routingDecision:             recipientContext.decision,
		terminalAction:              terminalAction,
		verdicts:                    recipientContext.verdicts,
		acceptedTaskID:              acceptedTaskID,
		copies:                      d.copies,
	}
}

// publishTasks publishes the accepted tasks and records the withheld ones.
func (d *dataRun) publishTasks(ctx context.Context) error {
	s := d.s
	publishedTasks, suppressedTasks, err := acceptEgressTasks(ctx, s.acceptor, d.copies, d.egressTasks, d.transactionRef)
	if err == nil {
		d.suppressedTasks = suppressedTasks
	}
	if err != nil {
		d.commandReason = "task_publish_failed"
		d.failureCause = err
		d.failureFields = []any{
			"task_count", len(d.egressTasks),
			"published_task_count", publishedTasks,
			"relay_task_count", d.relayTaskCount,
			"auto_reply_task_count", d.autoReplyTaskCount,
			"forward_task_count", d.forwardTaskCount,
			"s3_task_count", d.s3TaskCount,
			"spool_cleanup", "skipped_after_publish_attempt",
		}
		recordSpanError(d.span, err)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      queueFailureMessage(d.forwardTaskCount+d.s3TaskCount, d.relayTaskCount, d.autoReplyTaskCount, false),
		}
	}
	if err := recordWithheld(ctx, s.publisher, d.withheldTasks, d.acceptedAt); err != nil {
		d.commandReason = "withheld_task_record_failed"
		d.failureCause = err
		recordSpanError(d.span, err)
		return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to record accepted message"}
	}
	for _, reservation := range d.autoReplyReservations {
		if reservation == nil {
			continue
		}
		if commitErr := reservation.Commit(ctx); commitErr != nil {
			d.logger.Warn("failed to commit auto reply rate limit reservation after publish", "err", commitErr)
		}
	}
	return nil
}

// recordAcceptance publishes the acceptance ledger events and the metrics.
func (d *dataRun) recordAcceptance(ctx context.Context) error {
	d.messageBytes = d.headerBytes + d.bodyBytes
	inputs := d.acceptanceInputs()
	if err := mailledger.PublishAcceptanceBatchRequired(ctx, d.s.publisher, d.transactionRef, inputs); err != nil {
		d.commandReason = "acceptance_publish_failed"
		d.failureCause = err
		recordSpanError(d.span, err)
		return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to record accepted message"}
	}
	s := d.s
	s.publishAcceptanceNotifications(ctx, d.notificationInputs, d.acceptedAt)
	s.dataSuccessResponse = "message_ref=" + d.transactionRef
	s.metrics.recordAcceptedMessage(ctx, d.messageBytes, len(s.acceptedRecipients), len(d.contexts))
	s.metrics.recordEgressTaskCount(ctx, "relay", d.relayTaskCount)
	s.metrics.recordEgressTaskCount(ctx, "auto_reply", d.autoReplyTaskCount)
	s.metrics.recordEgressTaskCount(ctx, "forward", d.forwardTaskCount)
	s.metrics.recordEgressTaskCount(ctx, "s3", d.s3TaskCount)
	s.acceptedMessages++
	d.recordAcceptanceTelemetry()
	return nil
}

// acceptanceInputs is one ledger event per workspace, listener, and stream.
func (d *dataRun) acceptanceInputs() []mailledger.AcceptanceInput {
	inputs := make([]mailledger.AcceptanceInput, 0, len(d.contexts))
	seen := make(map[string]struct{}, len(d.contexts))
	for _, recipientContext := range d.contexts {
		if recipientContext.decision.TerminalAction == actionReject {
			continue
		}
		streamType := toEgressMailStreamType(recipientContext.listener.StreamType)
		key := strings.Join([]string{
			recipientContext.recipient.route.TenantID.String(),
			recipientContext.listener.ID.String(),
			streamType.String(),
		}, "\x00")
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		var scanUnits uint64
		if recipientContext.rspamdScanned {
			scanUnits = 1
		}
		inputs = append(inputs, mailledger.AcceptanceInput{
			EventType:         events.MailEventType_MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED,
			SourceService:     mailledger.SourceSMTPMTA,
			TenantID:          recipientContext.recipient.route.TenantID.String(),
			ListenerID:        recipientContext.listener.ID.String(),
			Direction:         events.MailDirection_MAIL_DIRECTION_INBOUND,
			StreamType:        streamType,
			TransactionRef:    d.transactionRef,
			Sender:            d.s.mailFrom,
			SizeBytes:         uint64(d.messageBytes), // #nosec G115 -- byte count just written is non-negative
			OccurredAt:        d.acceptedAt,
			AcceptedEMLSHA256: d.digest[:],
			RspamdScanUnits:   scanUnits,
		})
	}
	return inputs
}

// publishedEgressTaskCount is the number of tasks the accept path queued, excluding the ones it
// suppressed at acceptance.
func (d *dataRun) publishedEgressTaskCount() int {
	published := len(d.egressTasks) - d.suppressedTasks
	if published < 0 {
		return 0
	}
	return published
}

// recordAcceptanceTelemetry records the accepted span event and the debug log.
func (d *dataRun) recordAcceptanceTelemetry() {
	s := d.s
	d.span.SetAttributes(
		attribute.String("corbie.smtp.message_outcome", "accepted"),
		attribute.String("corbie.smtp.message_ref", d.transactionRef),
	)
	d.span.SetAttributes(
		attribute.Int("corbie.smtp.context_count", len(d.contexts)),
		attribute.Int("corbie.smtp.egress_task_count", d.publishedEgressTaskCount()),
		attribute.Int("corbie.smtp.suppressed_task_count", d.suppressedTasks),
		attribute.Int("corbie.smtp.relay_task_count", d.relayTaskCount),
		attribute.Int("corbie.smtp.auto_reply_task_count", d.autoReplyTaskCount),
		attribute.Int("corbie.smtp.forward_task_count", d.forwardTaskCount),
		attribute.Int("corbie.smtp.s3_task_count", d.s3TaskCount),
		attribute.Int("corbie.smtp.suppressed_context_count", d.suppressedContexts),
	)
	if s.span != nil {
		s.span.AddEvent("smtp mta message accepted", trace.WithAttributes(
			attribute.Int64("corbie.smtp.header_bytes", d.headerBytes),
			attribute.Int64("corbie.smtp.body_bytes", d.bodyBytes),
			attribute.Int64("corbie.smtp.message_bytes", d.messageBytes),
			attribute.Int("corbie.smtp.recipient_count", len(s.acceptedRecipients)),
			attribute.Int("corbie.smtp.context_count", len(d.contexts)),
			attribute.Int("corbie.smtp.egress_task_count", d.publishedEgressTaskCount()),
			attribute.Int("corbie.smtp.suppressed_task_count", d.suppressedTasks),
			attribute.Int("corbie.smtp.suppressed_context_count", d.suppressedContexts),
		))
	}
	logFields := telemetry.AppendMailboxFields([]any{
		"message_ref", d.transactionRef,
		"recipient_count", len(s.acceptedRecipients),
		"context_count", len(d.contexts),
		"egress_task_count", d.publishedEgressTaskCount(),
		"suppressed_task_count", d.suppressedTasks,
		"relay_task_count", d.relayTaskCount,
		"auto_reply_task_count", d.autoReplyTaskCount,
		"forward_task_count", d.forwardTaskCount,
		"s3_task_count", d.s3TaskCount,
		"suppressed_context_count", d.suppressedContexts,
		"header_bytes", d.headerBytes,
		"body_bytes", d.bodyBytes,
		"message_bytes", d.messageBytes,
	}, "mail_from", s.mailFrom)
	d.logger.Debug("accepted smtp mta message", logFields...)
}

// releaseReservations releases the data and message limits and auto-reply
// reservations on every exit path.
func (d *dataRun) releaseReservations() {
	if d.dataReservation != nil {
		if err := d.dataReservation.Release(context.Background()); err != nil {
			d.logger.Warn("failed to release smtp mta data rate limit reservation", "err", err)
		}
	}
	if d.messageReservation != nil {
		if err := d.messageReservation.Release(context.Background()); err != nil {
			d.logger.Warn("failed to release smtp mta message rate limit reservation", "err", err)
		}
	}
	for _, reservation := range d.autoReplyReservations {
		if reservation == nil {
			continue
		}
		if err := reservation.Release(context.Background()); err != nil {
			d.logger.Warn("failed to release pending auto reply rate limit reservation", "err", err)
		}
	}
}

func (d *dataRun) logSuppressedAutoReply(recipientContext recipientContext, reason string) {
	d.logger.Debug(
		"suppressed smtp auto reply",
		"listener_id", recipientContext.listener.ID.String(),
		"reason", reason,
		"recipient_hash", telemetry.HashLogValue(recipientContext.recipient.address),
		"recipient_domain", telemetry.MailboxDomain(recipientContext.recipient.address),
	)
}
