// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"uuid"

	ravenio "github.com/synqronlabs/raven/io"
	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	mailledger "corbie.sh/ledger"
	"corbie.sh/mail/mailbody"
	"corbie.sh/routing/actionvalidation"
	"corbie.sh/scratchfs"
	"corbie.sh/telemetry"
)

// submissionRun is one submission DATA transaction's state across its phases.
type submissionRun struct {
	s              *session
	span           trace.Span
	startedAt      time.Time
	transactionRef string
	headerBytes    int64
	bodyBytes      int64
	messageBytes   int64
	commandReason  string

	parsedHeaders   mail.Headers
	clientMessageID string
	messageRef      string
	routingDecision routingDecision
	routingAttrs    []attribute.KeyValue
	terminalAction  terminalActionResult
	headerPlan      headerPlan
	// signingDomain is the verified From domain that signs null-sender mail.
	signingDomain string
	acceptedAt    time.Time
	bodyRelPath   string
	bodyPath      string
	bodyHas8Bit   bool

	throttle              reservation
	scratch               *scratchCopy
	notificationTasks     []*events.SmtpEgressTask
	recipientHeaders      map[string]string
	egressTasks           int
	canonicalMessageBytes int64
}

// reservation is the reputation throttle's release handle.
type reservation interface {
	Release(context.Context) error
}

func (s *session) newSubmissionRun(headerBytes int64) (*submissionRun, context.Context) {
	transactionRef := uuid.New().String()
	s.transactionRef = transactionRef
	s.dataSuccessResponse = ""
	ctx, span := s.startSpan(
		"smtp.submission.data",
		attribute.String("corbie.smtp.mail_from_domain", telemetry.MailboxDomain(s.from)),
		attribute.Int("corbie.smtp.recipient_count", len(s.to)),
		attribute.Int64("corbie.smtp.header_bytes", headerBytes),
		attribute.String("corbie.smtp.transaction_ref", transactionRef),
	)
	return &submissionRun{
		s: s, span: span, startedAt: time.Now(),
		transactionRef: transactionRef, headerBytes: headerBytes, messageBytes: headerBytes,
		recipientHeaders: map[string]string{},
	}, ctx
}

func (r *submissionRun) finish(ctx context.Context, resultErr *error) {
	r.s.finishCommand(ctx, r.span, "DATA", r.startedAt, *resultErr, r.commandReason)
}

// reject records the reason and answers with the rejection. Once the body is
// spooled, every rejection reports its size.
func (r *submissionRun) reject(ctx context.Context, rejection dataRejection) error {
	if r.bodyPath != "" && !rejection.hasBodyBytes {
		rejection.bodyBytes, rejection.hasBodyBytes = r.bodyBytes, true
	}
	r.commandReason = rejection.reason
	return r.s.rejectDataMessage(ctx, r.span, rejection)
}

// prepareEnvelope authenticates, parses, and normalizes the headers and the
// recipient list before routing.
func (r *submissionRun) prepareEnvelope(ctx context.Context, headers ravenserver.MessageHeaders) error {
	s := r.s
	if err := s.checkAuth(ctx, "DATA"); err != nil {
		r.commandReason = submissionCommandReason(err)
		return err
	}
	r.parsedHeaders = mail.ParseHeaders(headers)
	if err := validateSubmissionHeaders(r.parsedHeaders); err != nil {
		r.commandReason = "invalid_headers"
		return s.rejectInvalidSubmissionHeaders(ctx, r.span, &r.parsedHeaders, err, r.commandReason)
	}
	r.clientMessageID = strings.TrimSpace(r.parsedHeaders.Get(messageIDHeader))
	r.messageRef = submissionMessageRef(s.tenantID, s.listener.ID, r.clientMessageID, r.transactionRef)
	if err := r.authorizeFrom(ctx); err != nil {
		return err
	}
	stripReservedHeaders(&r.parsedHeaders)
	updatedRecipients, bccRecipientCount, err := stripBccHeaders(&r.parsedHeaders, s.to)
	if err != nil {
		return r.reject(ctx, dataRejection{
			smtpError:   &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to process Bcc header"},
			cause:       err,
			headerBytes: r.headerBytes,
			reason:      "bcc_processing_failed",
			logLevel:    slog.LevelError,
			logMessage:  "failed to process smtp submission bcc header",
		})
	}
	if err := validateSubmissionRecipientCount(updatedRecipients); err != nil {
		return r.reject(ctx, tooManySubmissionRecipientsRejection(r.headerBytes, err))
	}
	s.to = updatedRecipients
	r.span.SetAttributes(attribute.Int("corbie.smtp.recipient_count", len(s.to)))
	if bccRecipientCount > 0 {
		r.span.SetAttributes(attribute.Int("corbie.smtp.bcc_recipient_count", bccRecipientCount))
	}
	return nil
}

// authorizeFrom checks every From mailbox against the listener's verified, granted domains. Mail
// with a null reverse path also needs exactly one such domain, which then signs it.
func (r *submissionRun) authorizeFrom(ctx context.Context) error {
	s := r.s
	verifiedFromDomains, err := s.validateFromHeaderDomains(ctx, r.parsedHeaders.Get("From"))
	if err != nil {
		reason := sendingDomainRejectionReason(err)
		smtpCode := 550
		enhancedCode := ravenserver.EnhancedCode{5, 7, 1}
		message := "From header must use a verified domain granted to this submission listener"
		logLevel := slog.LevelWarn
		if errors.Is(err, errSendingDomainLookup) {
			smtpCode = 451
			enhancedCode = ravenserver.EnhancedCode{4, 3, 0}
			message = "unable to verify From header domain authorization"
			logLevel = slog.LevelError
		}
		return r.reject(ctx, dataRejection{
			smtpError:   &ravenserver.SMTPError{Code: smtpCode, EnhancedCode: enhancedCode, Message: message},
			cause:       err,
			headerBytes: r.headerBytes,
			reason:      reason,
			logLevel:    logLevel,
			logMessage:  "rejected smtp submission message",
		})
	}
	if len(verifiedFromDomains) > 0 {
		names := make([]string, 0, len(verifiedFromDomains))
		for _, domain := range verifiedFromDomains {
			names = append(names, domain.DomainName)
		}
		r.span.SetAttributes(attribute.StringSlice("corbie.smtp.from_verified_domains", names))
	}
	if s.from != "" {
		return nil
	}
	if len(verifiedFromDomains) != 1 {
		return r.reject(ctx, dataRejection{
			smtpError: &ravenserver.SMTPError{
				Code: 550, EnhancedCode: ravenserver.EnhancedCode{5, 7, 1},
				Message: "a null MAIL FROM needs a From header with one verified domain granted to this submission listener",
			},
			cause:       fmt.Errorf("null reverse path with %d verified From domains", len(verifiedFromDomains)),
			headerBytes: r.headerBytes,
			reason:      "null_sender_from_domains",
			logLevel:    slog.LevelWarn,
			logMessage:  "rejected smtp submission message",
		})
	}
	r.signingDomain = verifiedFromDomains[0].DomainName
	return nil
}

// resolveRoute evaluates routing and the terminal action, refusing an
// unreachable one.
func (r *submissionRun) resolveRoute(ctx context.Context) error {
	s := r.s
	decision, err := s.resolveRoutingDecision(ctx, routingMessage{
		headers: r.parsedHeaders, ref: r.messageRef,
		headerBytes: r.headerBytes, bodyBytes: r.bodyBytes, has8Bit: r.bodyHas8Bit,
	})
	if err != nil {
		if errors.Is(err, errSubmissionRecipientLimit) {
			return r.reject(ctx, tooManySubmissionRecipientsRejection(r.headerBytes, err))
		}
		return r.reject(ctx, dataRejection{
			smtpError:   &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to resolve routing action"},
			cause:       err,
			headerBytes: r.headerBytes,
			reason:      "routing_evaluation_failed",
			logLevel:    slog.LevelError,
			logMessage:  "smtp submission routing evaluation failed",
		})
	}
	r.routingDecision = decision
	if len(decision.AdditionalRecipients) > 0 {
		s.to = actionvalidation.MergeRecipients(s.to, decision.AdditionalRecipients)
		r.span.SetAttributes(attribute.Int("corbie.smtp.recipient_count", len(s.to)))
	}
	if err := validateSubmissionRecipientCount(s.to); err != nil {
		return r.reject(ctx, tooManySubmissionRecipientsRejection(r.headerBytes, err))
	}
	r.routingAttrs = decision.traceAttributes()
	r.span.SetAttributes(r.routingAttrs...)
	s.span.AddEvent("smtp submission routing resolved", trace.WithAttributes(r.routingAttrs...))
	terminalAction, err := resolveTerminalAction(decision)
	if err != nil {
		logFields := []any{
			"routing_terminal_action", decision.TerminalAction,
			"routing_used_listener_default", decision.UsedListenerDefault,
		}
		if revision := decision.scriptRevision(); revision > 0 {
			logFields = append(logFields, "routing_script_revision", revision)
		}
		return r.reject(ctx, dataRejection{
			smtpError:      &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to prepare terminal routing action"},
			cause:          err,
			headerBytes:    r.headerBytes,
			reason:         "routing_action_failed",
			logLevel:       slog.LevelError,
			logMessage:     "smtp submission routing action failed",
			extraLogFields: logFields,
		})
	}
	r.terminalAction = terminalAction
	return nil
}

// rejectRouted reports a terminal reject or defer before the message is stored.
func (r *submissionRun) rejectRouted(ctx context.Context) (bool, error) {
	action := r.terminalAction
	if action.smtpError == nil {
		return false, nil
	}
	s := r.s
	attrs := []attribute.KeyValue{
		attribute.String("corbie.smtp.rejection_reason", "routing_reject"),
		attribute.Int64("corbie.smtp.header_bytes", r.headerBytes),
		attribute.Int64("corbie.smtp.body_bytes", r.bodyBytes),
		attribute.Int64("corbie.smtp.message_bytes", r.messageBytes),
		attribute.Int("corbie.smtp.recipient_count", len(s.to)),
		attribute.String("corbie.smtp.disposition", action.disposition),
	}
	attrs = append(attrs, r.routingAttrs...)
	if action.auditReason != "" {
		attrs = append(attrs, attribute.String("corbie.smtp.routing_audit_reason", action.auditReason))
	}
	r.commandReason = "routing_reject"
	outcome := "rejected"
	if action.disposition == "deferred" {
		r.commandReason = "routing_defer"
		outcome = "deferred"
	}
	r.span.SetAttributes(
		attribute.String("corbie.smtp.message_outcome", outcome),
		attribute.String("corbie.smtp.disposition", action.disposition),
		attribute.String("corbie.smtp.rejection_reason", r.commandReason),
	)
	s.metrics.recordMessageOutcome(ctx, s.listener.StreamType, outcome, r.routingDecision.TerminalAction, r.routingDecision.UsedListenerDefault, r.commandReason)
	recordSpanError(r.span, action.smtpError)
	s.span.AddEvent("smtp submission message rejected", trace.WithAttributes(attrs...))
	logFields := telemetry.AppendHashedField([]any{
		"recipient_count", len(s.to),
		"header_bytes", r.headerBytes,
		"body_bytes", r.bodyBytes,
		"message_bytes", r.messageBytes,
		"tls_version", tlsVersion(s.conn),
		"accepted_messages", s.acceptedMessages,
		"disposition", action.disposition,
		"routing_terminal_action", r.routingDecision.TerminalAction,
		"routing_used_listener_default", r.routingDecision.UsedListenerDefault,
		"smtp_status_code", action.smtpError.Code,
		"enhanced_status_code", action.smtpError.EnhancedCode.String(),
		"message", action.smtpError.Message,
	}, "auth_identity_hash", s.conn.AuthIdentity())
	logFields = telemetry.AppendMailboxFields(logFields, "mail_from", s.from)
	if revision := r.routingDecision.scriptRevision(); revision > 0 {
		logFields = append(logFields, "routing_script_revision", revision)
	}
	if action.auditReason != "" {
		logFields = append(logFields, "routing_audit_reason", action.auditReason)
	}
	telemetry.LoggerWithTrace(s.logger, ctx).Warn("rejected smtp submission message", logFields...)
	return true, action.smtpError
}

// finishEnvelope applies the throttle, header edits, and the header plan.
func (r *submissionRun) finishEnvelope(ctx context.Context) (runErr error) {
	s := r.s
	if r.terminalAction.smtpDelivery != nil && s.reputationThrottle != nil {
		reserved, err := s.reputationThrottle.Reserve(ctx, s.tenantID, len(s.to))
		if err != nil {
			return r.reject(ctx, dataRejection{
				smtpError:   smtpReputationRateLimitError(err),
				cause:       err,
				headerBytes: r.headerBytes,
				reason:      "rate_limited",
				logLevel:    slog.LevelWarn,
				logMessage:  "rejected smtp submission message",
			})
		}
		r.throttle = reserved
		defer func() {
			if runErr != nil {
				r.release(ctx)
			}
		}()
	}
	if err := applyHeaderOperations(&r.parsedHeaders, r.routingDecision.HeaderOperations); err != nil {
		return r.reject(ctx, dataRejection{
			smtpError:   &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to apply message header modifications"},
			cause:       err,
			headerBytes: r.headerBytes,
			reason:      "modify_header_failed",
			logLevel:    slog.LevelError,
			logMessage:  "failed to apply smtp submission header modifications",
			extraLogFields: []any{
				"routing_terminal_action", r.routingDecision.TerminalAction,
				"routing_used_listener_default", r.routingDecision.UsedListenerDefault,
			},
		})
	}
	if err := validateSubmissionHeaders(r.parsedHeaders); err != nil {
		r.commandReason = "invalid_headers_after_modification"
		return s.rejectInvalidSubmissionHeaders(ctx, r.span, &r.parsedHeaders, err, r.commandReason)
	}
	plan, err := prepareHeaders(&r.parsedHeaders, s.domain, len(s.to))
	if err != nil {
		return r.reject(ctx, dataRejection{
			smtpError:   &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to generate message identifier"},
			cause:       err,
			headerBytes: r.headerBytes,
			reason:      "message_id_generation_failed",
			logLevel:    slog.LevelError,
			logMessage:  "failed to stamp smtp submission message identifiers",
		})
	}
	r.headerPlan = plan
	if err := validateSubmissionHeaders(r.parsedHeaders); err != nil {
		r.commandReason = "invalid_headers_after_message_id"
		return s.rejectInvalidSubmissionHeaders(ctx, r.span, &r.parsedHeaders, err, r.commandReason)
	}
	r.span.SetAttributes(attribute.String("corbie.smtp.x_corbie_id", plan.submissionMessageID))
	if plan.finalMessageID != "" {
		r.span.SetAttributes(attribute.String("corbie.smtp.message_id", plan.finalMessageID))
	}
	if plan.originalMessageID != "" {
		r.span.SetAttributes(attribute.String("corbie.smtp.original_message_id", plan.originalMessageID))
	}
	r.acceptedAt = time.Now().UTC()
	return nil
}

// spoolBody writes and validates the body before routing, so the routing
// script sees its size and 8-bit content and the effective body type. The
// scratch path is keyed by the transaction: the Message-ID is assigned later.
func (r *submissionRun) spoolBody(ctx context.Context, body io.Reader) (runErr error) {
	s := r.s
	if body == nil {
		body = strings.NewReader("")
	}
	r.bodyRelPath = bodyScratchRelativePath(s.tenantID, s.listener.ID, r.transactionRef, time.Now())
	bodyPath, bodyBytes, bodyHas8Bit, err := streamBodyToSpool(s.scratchRoot(), r.bodyRelPath, body)
	if err != nil {
		if errors.Is(err, ravenio.Err8BitIn7BitMode) {
			return r.reject(ctx, dataRejection{
				smtpError:   &ravenserver.SMTPError{Code: 554, EnhancedCode: ravenserver.EnhancedCode{5, 6, 0}, Message: "message body is not 7-bit clean; resend with BODY=8BITMIME"},
				cause:       err,
				headerBytes: r.headerBytes,
				reason:      "body_not_7bit_clean",
				logLevel:    slog.LevelWarn,
				logMessage:  "rejected smtp submission message body containing 8-bit data in 7BIT mode",
			})
		}
		if errors.Is(err, ravenserver.ErrMessageTooLarge) {
			return r.reject(ctx, dataRejection{
				smtpError:   &ravenserver.SMTPError{Code: 552, EnhancedCode: ravenserver.EnhancedCode{5, 3, 4}, Message: "message size exceeds limit"},
				cause:       err,
				headerBytes: r.headerBytes,
				reason:      "message_too_large",
				logLevel:    slog.LevelWarn,
				logMessage:  "rejected smtp submission message body over the size limit",
			})
		}
		return r.reject(ctx, dataRejection{
			smtpError:   &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to spool message body"},
			cause:       err,
			headerBytes: r.headerBytes,
			reason:      "body_spool_failed",
			logLevel:    slog.LevelError,
			logMessage:  "failed to spool smtp submission message body",
		})
	}
	r.bodyPath, r.bodyBytes, r.bodyHas8Bit = bodyPath, bodyBytes, bodyHas8Bit
	s.bodyType = mailbody.EffectiveBodyType(s.bodyType, bodyHas8Bit)
	s.capacity.UseScratch(bodyBytes)
	defer func() {
		if runErr != nil {
			s.capacity.FreeScratch(bodyBytes)
			_ = os.Remove(bodyPath)
		}
	}()
	r.messageBytes = r.headerBytes + r.bodyBytes
	r.span.SetAttributes(attribute.Int64("corbie.smtp.message_bytes", r.messageBytes))
	bodyFile, openErr := scratchfs.Open(s.scratchRoot(), bodyPath)
	if openErr != nil {
		return r.reject(ctx, dataRejection{
			smtpError:    &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to open spooled message body"},
			cause:        openErr,
			headerBytes:  r.headerBytes,
			bodyBytes:    r.bodyBytes,
			hasBodyBytes: true,
			reason:       "body_open_failed",
			logLevel:     slog.LevelError,
			logMessage:   "failed to open spooled smtp submission message body",
		})
	}
	mimeErr := mail.ValidateMIMEStream(r.parsedHeaders, bodyFile, mail.MIMEWalkOptions{})
	if closeErr := bodyFile.Close(); closeErr != nil && mimeErr == nil {
		mimeErr = fmt.Errorf("close spooled message body %q: %w", bodyPath, closeErr)
	}
	if mimeErr == nil {
		return nil
	}
	return r.reject(ctx, dataRejection{
		smtpError:    &ravenserver.SMTPError{Code: 550, EnhancedCode: ravenserver.EnhancedCode{5, 6, 0}, Message: fmt.Sprintf("invalid message body: %v", mimeErr)},
		cause:        mimeErr,
		headerBytes:  r.headerBytes,
		bodyBytes:    r.bodyBytes,
		hasBodyBytes: true,
		reason:       "invalid_body",
		logLevel:     slog.LevelWarn,
		logMessage:   "rejected smtp submission message",
	})
}

// prepareCopy copies the accepted message into the spool.
func (r *submissionRun) prepareCopy(ctx context.Context) error {
	scratch, err := prepareScratchCopy(r.s.scratchRoot(), r.s.tenantID, r.s.listener.ID, r.headerPlan, r.bodyPath, r.acceptedAt)
	if err != nil {
		return r.reject(ctx, dataRejection{
			smtpError:    &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to prepare message"},
			cause:        err,
			headerBytes:  r.headerBytes,
			bodyBytes:    r.bodyBytes,
			hasBodyBytes: true,
			reason:       "message_copy_failed",
			logLevel:     slog.LevelError,
			logMessage:   "failed to copy smtp submission message to scratch",
		})
	}
	r.scratch = scratch
	r.s.capacity.UseScratch(scratch.size)
	return nil
}

// queueTasks builds and publishes the egress tasks.
func (r *submissionRun) queueTasks(ctx context.Context) error {
	s := r.s
	if r.terminalAction.disposition == "dropped" || r.terminalAction.smtpDelivery == nil {
		return nil
	}
	tasks, err := buildEgressTasks(egressTaskInput{
		tenantID:        s.tenantID,
		listenerID:      s.listener.ID,
		domain:          s.domain,
		acceptedAt:      r.acceptedAt,
		copy:            r.scratch,
		mailFrom:        s.from,
		signingDomain:   r.signingDomain,
		recipients:      s.to,
		bodyType:        s.bodyType,
		requireTLS:      s.requireTLS,
		deliveryBy:      s.deliveryBy,
		headerPlan:      r.headerPlan,
		transactionRef:  r.messageRef,
		bodyPath:        r.bodyPath,
		streamType:      s.listener.StreamType,
		routingDecision: r.routingDecision,
		deduplicate:     r.clientMessageID != "",
	}, r.terminalAction.smtpDelivery)
	if err != nil {
		if _, ok := errors.AsType[invalidSubmissionHeadersError](err); ok {
			r.commandReason = "invalid_headers_after_message_id"
			return s.rejectInvalidSubmissionHeaders(ctx, r.span, &r.parsedHeaders, err, r.commandReason)
		}
		return r.reject(ctx, dataRejection{
			smtpError:    &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to prepare egress tasks"},
			cause:        err,
			headerBytes:  r.headerBytes,
			bodyBytes:    r.bodyBytes,
			hasBodyBytes: true,
			reason:       "egress_task_build_failed",
			logLevel:     slog.LevelError,
			logMessage:   "failed to build smtp submission egress tasks",
			extraLogFields: []any{
				"routing_terminal_action", r.routingDecision.TerminalAction,
				"routing_used_listener_default", r.routingDecision.UsedListenerDefault,
			},
		})
	}
	r.egressTasks = len(tasks)
	r.notificationTasks = tasks
	for _, task := range tasks {
		r.recipientHeaders[task.GetMetadata().GetTaskId()] = string(task.GetHeaderBlock())
	}
	r.span.SetAttributes(attribute.Int("corbie.smtp.egress_task_count", r.egressTasks))
	acceptTasks, err := s.egressPublisher.acceptTasks(ctx, tasks, r.terminalAction.smtpDelivery, s.listener.StreamType, submissionDedupeSource(r.clientMessageID, r.transactionRef))
	var result accept.Result
	if err == nil {
		result, err = r.scratch.accept(ctx, s.egressPublisher.acceptor, r.acceptedAt, acceptTasks)
	}
	if err != nil {
		return r.reject(ctx, dataRejection{
			smtpError:    &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to publish egress tasks"},
			cause:        err,
			headerBytes:  r.headerBytes,
			bodyBytes:    r.bodyBytes,
			hasBodyBytes: true,
			reason:       "egress_task_publish_failed",
			logLevel:     slog.LevelError,
			logMessage:   "failed to publish smtp submission egress tasks",
			extraLogFields: []any{
				"routing_terminal_action", r.routingDecision.TerminalAction,
				"routing_used_listener_default", r.routingDecision.UsedListenerDefault,
			},
		})
	}
	r.excludeSuppressed(result.Suppressed)
	r.canonicalMessageBytes = r.scratch.object.Size
	r.span.SetAttributes(
		attribute.String("corbie.smtp.payload_storage", "spool"),
		attribute.Int64("corbie.smtp.canonical_message_bytes", r.canonicalMessageBytes),
		attribute.String("corbie.smtp.spool_key", r.scratch.object.Key),
	)
	return nil
}

// excludeSuppressed removes tasks the accept path suppressed from the counts and the acceptance
// notifications. The ledger already records them as created and suppressed.
func (r *submissionRun) excludeSuppressed(suppressed []accept.Suppressed) {
	if len(suppressed) == 0 {
		return
	}
	ids := make(map[string]struct{}, len(suppressed))
	for _, task := range suppressed {
		ids[task.TaskID] = struct{}{}
	}
	kept := r.notificationTasks[:0]
	for _, task := range r.notificationTasks {
		if _, ok := ids[task.GetMetadata().GetTaskId()]; ok {
			continue
		}
		kept = append(kept, task)
	}
	r.notificationTasks = kept
	for id := range ids {
		delete(r.recipientHeaders, id)
	}
	r.egressTasks -= len(suppressed)
	if r.egressTasks < 0 {
		r.egressTasks = 0
	}
}

// publishAcceptance records the acceptance fact.
func (r *submissionRun) publishAcceptance(ctx context.Context) error {
	s := r.s
	if err := mailledger.PublishAcceptanceBatchRequired(ctx, s.egressPublisher.pub, r.messageRef, []mailledger.AcceptanceInput{{
		EventType:      events.MailEventType_MAIL_EVENT_TYPE_MESSAGE_SUBMISSION_ACCEPTED,
		SourceService:  mailledger.SourceSMTPSubmission,
		TenantID:       s.tenantID.String(),
		ListenerID:     s.listener.ID.String(),
		Direction:      events.MailDirection_MAIL_DIRECTION_OUTBOUND,
		StreamType:     toEgressMailStreamType(s.listener.StreamType),
		TransactionRef: r.messageRef,
		Sender:         s.from,
		SizeBytes:      uint64(r.messageBytes), // #nosec G115 -- byte count just written is non-negative
		OccurredAt:     r.acceptedAt,
	}}); err != nil {
		return r.reject(ctx, dataRejection{
			smtpError:    &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to record accepted message"},
			cause:        err,
			headerBytes:  r.headerBytes,
			bodyBytes:    r.bodyBytes,
			hasBodyBytes: true,
			reason:       "acceptance_publish_failed",
			logLevel:     slog.LevelError,
			logMessage:   "failed to publish smtp submission acceptance fact",
		})
	}
	return nil
}

// record sends the notifications, metrics, and log for an accepted message.
func (r *submissionRun) record(ctx context.Context) error {
	s := r.s
	if len(r.notificationTasks) == 0 && r.terminalAction.disposition == "dropped" && s.notifications.Builder != nil && s.notifications.Publisher != nil {
		r.notificationTasks = s.droppedAcceptanceTasks(ctx, r.scratch, egressTaskInput{
			tenantID: s.tenantID, listenerID: s.listener.ID, domain: s.domain,
			acceptedAt: r.acceptedAt, copy: r.scratch, mailFrom: s.from,
			bodyType: s.bodyType, requireTLS: s.requireTLS,
			deliveryBy: s.deliveryBy, headerPlan: r.headerPlan, transactionRef: r.messageRef,
			bodyPath: r.bodyPath, streamType: s.listener.StreamType, routingDecision: r.routingDecision,
		})
	}
	s.publishAcceptanceNotifications(ctx, r.scratch, r.notificationTasks, r.recipientHeaders, r.acceptedAt)
	s.dataSuccessResponse = "message_ref=" + r.messageRef
	s.metrics.recordMessageOutcome(ctx, s.listener.StreamType, r.terminalAction.disposition, r.routingDecision.TerminalAction, r.routingDecision.UsedListenerDefault, "")
	s.metrics.recordAcceptedMessage(ctx, acceptedMessage{
		streamType:          s.listener.StreamType,
		disposition:         r.terminalAction.disposition,
		terminalAction:      r.routingDecision.TerminalAction,
		usedListenerDefault: r.routingDecision.UsedListenerDefault,
		recipients:          len(s.to),
		egressTasks:         r.egressTasks,
		bytes:               r.messageBytes,
	})
	s.acceptedMessages++
	r.recordTelemetry(ctx)
	return nil
}

// recordTelemetry records the accepted span event and the debug log.
func (r *submissionRun) recordTelemetry(ctx context.Context) {
	s := r.s
	r.span.SetAttributes(
		attribute.String("corbie.smtp.message_outcome", "accepted"),
		attribute.String("corbie.smtp.disposition", r.terminalAction.disposition),
		attribute.String("corbie.smtp.message_ref", r.messageRef),
	)
	acceptedAttrs := []attribute.KeyValue{
		attribute.Int64("corbie.smtp.header_bytes", r.headerBytes),
		attribute.Int64("corbie.smtp.body_bytes", r.bodyBytes),
		attribute.Int64("corbie.smtp.message_bytes", r.messageBytes),
		attribute.Int("corbie.smtp.recipient_count", len(s.to)),
		attribute.String("corbie.smtp.disposition", r.terminalAction.disposition),
	}
	acceptedAttrs = append(acceptedAttrs, r.routingAttrs...)
	if r.egressTasks > 0 {
		acceptedAttrs = append(acceptedAttrs, attribute.Int("corbie.smtp.egress_task_count", r.egressTasks))
	}
	if r.terminalAction.auditReason != "" {
		acceptedAttrs = append(acceptedAttrs, attribute.String("corbie.smtp.routing_audit_reason", r.terminalAction.auditReason))
	}
	if r.scratch.object.Key != "" {
		acceptedAttrs = append(
			acceptedAttrs,
			attribute.String("corbie.smtp.payload_storage", "spool"),
			attribute.Int64("corbie.smtp.canonical_message_bytes", r.canonicalMessageBytes),
			attribute.String("corbie.smtp.spool_key", r.scratch.object.Key),
		)
	}
	s.span.AddEvent("smtp submission message accepted", trace.WithAttributes(acceptedAttrs...))
	logFields := telemetry.AppendHashedField([]any{
		"message_ref", r.messageRef,
		"recipient_count", len(s.to),
		"header_bytes", r.headerBytes,
		"body_bytes", r.bodyBytes,
		"message_bytes", r.messageBytes,
		"tls_version", tlsVersion(s.conn),
		"accepted_messages", s.acceptedMessages,
		"disposition", r.terminalAction.disposition,
	}, "auth_identity_hash", s.conn.AuthIdentity())
	logFields = telemetry.AppendMailboxFields(logFields, "mail_from", s.from)
	if r.egressTasks > 0 {
		logFields = append(logFields, "egress_task_count", r.egressTasks)
	}
	if r.scratch.object.Key != "" {
		logFields = append(logFields, "payload_storage", "spool", "canonical_message_bytes", r.canonicalMessageBytes)
	}
	logFields = append(
		logFields,
		"routing_terminal_action", r.routingDecision.TerminalAction,
		"routing_used_listener_default", r.routingDecision.UsedListenerDefault,
	)
	if revision := r.routingDecision.scriptRevision(); revision > 0 {
		logFields = append(logFields, "routing_script_revision", revision)
	}
	if r.terminalAction.auditReason != "" {
		logFields = append(logFields, "routing_audit_reason", r.terminalAction.auditReason)
	}
	telemetry.LoggerWithTrace(s.logger, ctx).Debug("accepted smtp submission message", logFields...)
}

// release frees the reputation throttle reservation.
func (r *submissionRun) release(ctx context.Context) {
	if r.throttle == nil {
		return
	}
	if err := r.throttle.Release(ctx); err != nil {
		telemetry.LoggerWithTrace(r.s.logger, ctx).Warn("failed to release smtp submission reputation throttle reservation", "err", err)
	}
}
