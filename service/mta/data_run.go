package mta

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	events "corbie.sh/api/proto/gen/corbie/v1"
	mailledger "corbie.sh/ledger"
	"corbie.sh/mail/mailbody"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/mail/smtputf8"
	"corbie.sh/scratchfs"
	"corbie.sh/telemetry"
)

// dataRun is one DATA transaction's state across its phases. Keeping it in one
// value is why Data can stay an orchestration of small steps: every phase
// records its reason, cause, and fields here for the single deferred failure
// log and span finish.
type dataRun struct {
	s             *session
	span          trace.Span
	logger        *slog.Logger
	failureLogger *slog.Logger
	startedAt     time.Time

	transactionRef string
	headerBytes    int64
	bodyBytes      int64
	bodyBytesKnown bool
	commandReason  string
	failureCause   error
	failureFields  []any

	parsedHeaders               mail.Headers
	sourceMessageID             string
	acceptedAt                  time.Time
	bodyRelativePath            string
	bodyPath                    string
	messagePath                 string
	bodyHas8Bit                 bool
	authResults                 mailfacts.Auth
	authenticationResultsHeader string
	forwardArcSealContext       *events.ArcSealContext
	dsnAuthorization            inboundDSNAuthorization
	digest                      [sha256.Size]byte

	dataReservation    rateLimitReservation
	messageReservation rateLimitReservation
	copies             *scratchCopies
	scans              *recipientScans

	contexts              []recipientContext
	rejectCount           int
	notificationInputs    []mtaTaskInput
	egressTasks           []egressPublishTask
	withheldTasks         []egressPublishTask
	autoReplyReservations []pendingRateLimitReservation
	taskCountsByListener  map[uuid.UUID]int
	suppressedContexts    int
	relayTaskCount        int
	autoReplyTaskCount    int
	forwardTaskCount      int
	s3TaskCount           int
	messageBytes          int64
}

// newDataRun starts the transaction span and the run state.
func (s *session) newDataRun(headerBytes int64) (*dataRun, context.Context) {
	transactionRef := uuid.NewString()
	s.transactionRef = transactionRef
	s.dataSuccessResponse = ""
	ctx, span := s.startSpan(
		"smtp.mta.data",
		attribute.String("corbie.smtp.mail_from", s.mailFrom),
		attribute.Int("corbie.smtp.recipient_count", len(s.acceptedRecipients)),
		attribute.Int64("corbie.smtp.header_bytes", headerBytes),
		attribute.String("corbie.smtp.transaction_ref", transactionRef),
	)
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	return &dataRun{
		s: s, span: span, logger: logger,
		failureLogger: logger.With("support_ref", transactionRef),
		startedAt:     time.Now(), transactionRef: transactionRef, headerBytes: headerBytes,
	}, ctx
}

// finish logs whichever failure needs a support reference and ends the command.
func (d *dataRun) finish(ctx context.Context, resultErr *error) {
	if mtaDataFailureNeedsSupportReference(*resultErr, d.commandReason) {
		responseErr := *resultErr
		*resultErr = smtpErrorWithSupportReference(*resultErr, d.transactionRef)
		d.span.SetAttributes(attribute.String("corbie.smtp.support_ref", d.transactionRef))
		if d.failureCause == nil {
			d.failureCause = responseErr
		}
		fields := d.s.dataFailureLogFields(d.commandReason, d.failureCause, d.headerBytes, d.bodyBytes, d.bodyBytesKnown)
		d.failureLogger.Error("smtp mta transaction failed", append(fields, d.failureFields...)...)
	}
	d.s.finishCommand(ctx, d.span, "DATA", d.startedAt, *resultErr, d.commandReason)
}

// admit applies the transaction-level checks and reserves the data rate limit.
func (d *dataRun) admit(ctx context.Context) error {
	s := d.s
	if len(s.acceptedRecipients) == 0 {
		d.commandReason = "no_valid_recipients"
		smtpErr := &ravenserver.SMTPError{
			Code:         554,
			EnhancedCode: ravenserver.EnhancedCode{5, 5, 1},
			Message:      "no valid recipients accepted",
		}
		recordSpanError(d.span, smtpErr)
		return smtpErr
	}
	if s.evaluator == nil && !s.hasFeedbackRecipients() {
		d.commandReason = "evaluator_unavailable"
		d.failureCause = fmt.Errorf("smtp mta evaluator is nil")
		recordSpanError(d.span, d.failureCause)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to evaluate recipient routing",
		}
	}
	reservation, err := s.reserveDataAdmission(ctx)
	if err != nil {
		d.commandReason = "rate_limited"
		recordSpanError(d.span, err)
		return smtpRateLimitCommandError(err)
	}
	d.dataReservation = reservation
	return nil
}

// readAndSpool parses the headers, meters the body, writes both scratch files,
// and prepares the copies value.
func (d *dataRun) readAndSpool(headers ravenserver.MessageHeaders, body io.Reader) error {
	s := d.s
	d.parsedHeaders = mail.ParseHeaders(headers)
	d.sourceMessageID = normalizeMessageIDHeader(d.parsedHeaders.Get("Message-ID"))
	if d.sourceMessageID == "" {
		d.sourceMessageID = s.sessionID
	}
	if d.sourceMessageID != "" {
		d.span.SetAttributes(attribute.String("corbie.smtp.message_id", d.sourceMessageID))
	}
	if body == nil {
		body = strings.NewReader("")
	}
	if s.rateLimitsEnabled() && s.limitCfg.MaxMessageBytes > 0 && d.headerBytes > s.limitCfg.MaxMessageBytes {
		d.commandReason = "message_size_exceeded"
		smtpErr := smtpMessageTooLargeError()
		recordSpanError(d.span, smtpErr)
		return smtpErr
	}
	if err := d.spoolBody(body); err != nil {
		return err
	}
	if err := d.writeMessage(headers); err != nil {
		s.capacity.FreeScratch(d.bodyBytes)
		_ = os.Remove(d.bodyPath)
		return err
	}
	return nil
}

// spoolBody meters and writes the body, then refuses one that exceeded the
// message limit.
func (d *dataRun) spoolBody(body io.Reader) (runErr error) {
	s := d.s
	bodyReader := body
	bodyLimit := int64(0)
	if s.rateLimitsEnabled() && s.limitCfg.MaxMessageBytes > 0 {
		bodyLimit = s.limitCfg.MaxMessageBytes - d.headerBytes
		bodyReader = &io.LimitedReader{R: body, N: bodyLimit + 1}
	}
	d.acceptedAt = time.Now().UTC()
	d.bodyRelativePath = mtaBodyScratchRelativePath(s.sessionID, d.acceptedAt)
	bodyPath, bodyBytes, has8Bit, err := streamBodyToSpool(s.scratchRoot(), d.bodyRelativePath, bodyReader)
	if err != nil {
		d.commandReason = "body_spool_failed"
		d.failureCause = err
		recordSpanError(d.span, err)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to spool message body",
		}
	}
	d.bodyPath, d.bodyBytes, d.bodyHas8Bit = bodyPath, bodyBytes, has8Bit
	s.bodyType = mailbody.EffectiveBodyType(s.bodyType, has8Bit)
	d.bodyBytesKnown = true
	s.capacity.UseScratch(bodyBytes)
	defer func() {
		if runErr != nil {
			s.capacity.FreeScratch(bodyBytes)
			_ = os.Remove(bodyPath)
		}
	}()
	if s.rateLimitsEnabled() && s.limitCfg.MaxMessageBytes > 0 && bodyBytes > bodyLimit {
		d.commandReason = "message_size_exceeded"
		smtpErr := smtpMessageTooLargeError()
		recordSpanError(d.span, smtpErr)
		return smtpErr
	}
	return d.validateBody()
}

// writeMessage writes the raw message and prepares the copies value.
func (d *dataRun) writeMessage(headers ravenserver.MessageHeaders) error {
	s := d.s
	messagePath, digest, err := writeRawMessageToSpool(s.scratchRoot(), mtaMessageScratchRelativePath(s.sessionID, d.acceptedAt), headers, d.bodyPath)
	if err != nil {
		d.commandReason = "message_spool_failed"
		d.failureCause = err
		recordSpanError(d.span, err)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to spool message",
		}
	}
	d.messagePath, d.digest = messagePath, digest
	s.capacity.UseScratch(d.headerBytes + d.bodyBytes)
	d.copies = newScratchCopies(s.scratchRoot(), s.sessionID, d.acceptedAt)
	d.copies.capacity = s.capacity
	return nil
}

// validateBody refuses a body that is not parseable MIME, except for feedback
// and SRS-return messages, which are not routed.
func (d *dataRun) validateBody() error {
	s := d.s
	if s.hasFeedbackRecipients() || s.hasSRSReturnRecipients() {
		return nil
	}
	bodyFile, err := scratchfs.Open(s.scratchRoot(), d.bodyPath)
	if err != nil {
		d.commandReason = "body_open_failed"
		d.failureCause = err
		recordSpanError(d.span, err)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to open spooled message body",
		}
	}
	validateErr := mail.ValidateMIMEStream(d.parsedHeaders, bodyFile, mail.MIMEWalkOptions{})
	if closeErr := bodyFile.Close(); closeErr != nil && validateErr == nil {
		validateErr = fmt.Errorf("close spooled message body %q: %w", d.bodyPath, closeErr)
	}
	if validateErr == nil {
		return nil
	}
	d.failureCause = validateErr
	if !errors.Is(validateErr, io.EOF) {
		recordSpanError(d.span, validateErr)
	}
	d.commandReason = "body_validation_failed"
	if strings.HasPrefix(validateErr.Error(), "close spooled message body") {
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to validate spooled message body",
		}
	}
	recordSpanError(d.span, validateErr)
	return &ravenserver.SMTPError{
		Code:         550,
		EnhancedCode: ravenserver.EnhancedCode{5, 6, 0},
		Message:      fmt.Sprintf("invalid message body: %v", validateErr),
	}
}

// handleFeedback publishes a feedback report and finishes the transaction.
func (d *dataRun) handleFeedback(ctx context.Context) (bool, error) {
	s := d.s
	if !s.hasFeedbackRecipients() {
		return false, nil
	}
	reservation, err := s.reserveMessageAndTasks(ctx, nil)
	if err != nil {
		d.commandReason = "rate_limited"
		recordSpanError(d.span, err)
		return true, smtpRateLimitCommandError(err)
	}
	defer func() {
		if releaseErr := reservation.Release(context.Background()); releaseErr != nil {
			d.logger.Warn("failed to release smtp mta feedback rate limit reservation", "err", releaseErr)
		}
	}()
	if err := s.publishRawFeedbackReport(ctx, d.messagePath, d.headerBytes+d.bodyBytes, d.acceptedAt, d.transactionRef); err != nil {
		d.commandReason = "feedback_publish_failed"
		d.failureCause = err
		recordSpanError(d.span, err)
		if errors.Is(err, errFeedbackReportTooLarge) {
			return true, &ravenserver.SMTPError{Code: 552, EnhancedCode: ravenserver.EnhancedCode{5, 3, 4}, Message: "feedback report too large"}
		}
		return true, &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to process feedback report"}
	}
	s.acceptedMessages++
	s.metrics.recordAcceptedMessage(ctx, d.headerBytes+d.bodyBytes, len(s.acceptedRecipients), 1)
	d.commandReason = "feedback_report_accepted"
	s.dataSuccessResponse = "message_ref=" + d.transactionRef
	d.span.SetAttributes(
		attribute.String("corbie.smtp.message_outcome", "accepted"),
		attribute.String("corbie.smtp.message_ref", d.transactionRef),
	)
	d.logger.Debug("accepted smtp mta feedback report", "message_ref", d.transactionRef)
	return true, nil
}

// scanAndVerify runs the recipient scans and authentication concurrently.
func (d *dataRun) scanAndVerify(ctx context.Context) error {
	s := d.s
	if !s.hasSRSReturnRecipients() {
		scans, err := s.startRecipientScans(ctx, fileMessageSource{root: s.scratchRoot(), path: d.messagePath})
		if err != nil {
			d.commandReason = "recipient_context_resolution_failed"
			d.failureCause = fmt.Errorf("resolve recipient contexts: %w", err)
			recordSpanError(d.span, d.failureCause)
			return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to resolve recipient routing"}
		}
		d.scans = scans
	}
	if s.auth == nil {
		return nil
	}
	authCtx, authSpan := s.startSpanFromContext(ctx, "smtp.mta.verify_authentication", attribute.String("corbie.smtp.mail_from", s.mailFrom))
	authInput := s.authenticationInput()
	authInput.SPF = s.prefetchedSPF(authCtx, authInput)
	d.authResults = s.auth.Verify(authCtx, authInput, d.parsedHeaders, fileMessageSource{root: s.scratchRoot(), path: d.messagePath})
	authSpan.SetAttributes(
		attribute.String("corbie.smtp.auth.spf_status", d.authResults.SPF.Status),
		attribute.String("corbie.smtp.auth.dkim_status", d.authResults.DKIM.Status),
		attribute.String("corbie.smtp.auth.dmarc_status", d.authResults.DMARC.Status),
		attribute.String("corbie.smtp.auth.arc_status", d.authResults.ARC.Status),
	)
	authSpan.End()
	return nil
}

// authenticate derives the headers and authorizations that every routing
// context and task carries.
func (d *dataRun) authenticate() {
	s := d.s
	d.span.SetAttributes(
		attribute.Int64("corbie.smtp.body_bytes", d.bodyBytes),
		attribute.Int64("corbie.smtp.message_bytes", d.headerBytes+d.bodyBytes),
		attribute.String("corbie.smtp.auth.spf_status", d.authResults.SPF.Status),
		attribute.String("corbie.smtp.auth.dkim_status", d.authResults.DKIM.Status),
		attribute.String("corbie.smtp.auth.dmarc_status", d.authResults.DMARC.Status),
		attribute.String("corbie.smtp.auth.arc_status", d.authResults.ARC.Status),
	)
	if s.auth != nil {
		d.authenticationResultsHeader = formatAuthenticationResultsHeader(s.domain, d.authResults)
	}
	d.forwardArcSealContext = newForwardArcSealContext(d.authResults)
	d.dsnAuthorization = authorizeInboundDSN(s.mailFrom, d.parsedHeaders, d.authResults)
}

// handleSRSReturns publishes forwarding returns and finishes the transaction.
func (d *dataRun) handleSRSReturns(ctx context.Context) (bool, error) {
	s := d.s
	if !s.hasSRSReturnRecipients() {
		return false, nil
	}
	if err := s.publishSRSReturns(ctx, d.copies, d.messagePath, d.parsedHeaders, d.acceptedAt, d.headerBytes+d.bodyBytes); err != nil {
		d.failureCause = err
		recordSpanError(d.span, err)
		if errors.Is(err, errRateLimited) {
			d.commandReason = "rate_limited"
			return true, smtpRateLimitCommandError(err)
		}
		d.commandReason = "srs_return_publish_failed"
		return true, &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to process SRS return"}
	}
	d.commandReason = "srs_return_accepted"
	s.dataSuccessResponse = "support_ref=" + d.transactionRef
	d.span.SetAttributes(attribute.String("corbie.smtp.message_outcome", "accepted"))
	d.failureLogger.Info("accepted smtp mta SRS return",
		"reason", d.commandReason,
		"outcome", "accepted",
		"header_bytes", d.headerBytes,
		"body_bytes", d.bodyBytes,
		"message_bytes", d.headerBytes+d.bodyBytes,
		"recipient_count", len(s.acceptedRecipients),
	)
	return true, nil
}

// resolveContexts evaluates routing for every recipient, refuses a deferral or
// a whole-message rejection, and computes the accepted copy's digest.
func (d *dataRun) resolveContexts(ctx context.Context) error {
	s := d.s
	contexts, err := s.resolveRecipientContexts(ctx, d.authResults, d.scans, d.parsedHeaders, messageFacts{
		ref: d.transactionRef, headerBytes: d.headerBytes, bodyBytes: d.bodyBytes, has8Bit: d.bodyHas8Bit,
		receivedAt: d.acceptedAt, bodyPath: d.bodyPath, content: mailfacts.ContentFromFile(d.parsedHeaders, func() (io.ReadCloser, error) {
			return scratchfs.Open(s.scratchRoot(), d.bodyRelativePath)
		}),
	})
	if err != nil {
		d.commandReason = "recipient_context_resolution_failed"
		d.failureCause = fmt.Errorf("resolve recipient contexts: %w", err)
		recordSpanError(d.span, d.failureCause)
		return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to resolve recipient routing"}
	}
	d.contexts = contexts
	for _, recipientContext := range contexts {
		if recipientContext.decision.TerminalAction == actionDefer {
			d.commandReason = "routing_defer"
			recordSpanError(d.span, recipientContext.decision.SMTPResponse)
			s.reportScriptFaults(ctx, contexts, d.transactionRef, d.acceptedAt)
			return recipientContext.decision.SMTPResponse
		}
	}
	for _, recipientContext := range contexts {
		if recipientContext.decision.TerminalAction == actionReject {
			d.rejectCount++
		}
	}
	if d.rejectCount == len(contexts) && d.rejectCount > 0 {
		if err := s.persistRejectOutcomes(ctx, contexts, d.transactionRef, d.messagePath, "smtp_rejected"); err != nil {
			d.commandReason = "reject_audit_failed"
			d.failureCause = err
			recordSpanError(d.span, err)
			return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to record routing outcome"}
		}
		d.commandReason = "routing_reject"
		return contexts[0].decision.SMTPResponse
	}
	if d.authenticationResultsHeader != "" {
		digest, err := digestFileWithPrefix(s.scratchRoot(), d.messagePath, []byte(d.authenticationResultsHeader))
		if err != nil {
			d.commandReason = "message_digest_failed"
			d.failureCause = err
			recordSpanError(d.span, err)
			return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to process message"}
		}
		d.digest = digest
	}
	if d.rejectCount > 0 {
		if err := s.persistRejectOutcomes(ctx, contexts, d.transactionRef, d.messagePath, "mixed_suppressed"); err != nil {
			d.commandReason = "reject_audit_failed"
			d.failureCause = err
			recordSpanError(d.span, err)
			return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to record routing outcome"}
		}
	}
	return nil
}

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
		d.commandReason = "rate_limited"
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
	terminalActionType, terminalActionErr := terminalActionTypeForDecision(recipientContext.decision)
	acceptedTaskID := ""
	if terminalActionErr == nil {
		acceptedTaskID, err = d.acceptedNotification(recipientContext, effectiveRecipient, terminalActionType)
		if err != nil {
			return err
		}
	}
	if outcome.disposition != "suppressed" {
		if terminalActionErr != nil {
			d.commandReason = "terminal_action_resolution_failed"
			d.failureCause = terminalActionErr
			d.failureFields = mtaRecipientFailureFields(recipientContext)
			recordSpanError(d.span, terminalActionErr)
			return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to queue message tasks"}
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
		return d.addRelay(recipientContext, effectiveRecipient, acceptedTaskID, outcome.smtpDelivery)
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
	publishedTasks, err := acceptEgressTasks(ctx, s.acceptor, d.copies, d.egressTasks, d.transactionRef)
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

// recordAcceptanceTelemetry records the accepted span event and the debug log.
func (d *dataRun) recordAcceptanceTelemetry() {
	s := d.s
	d.span.SetAttributes(
		attribute.String("corbie.smtp.message_outcome", "accepted"),
		attribute.String("corbie.smtp.message_ref", d.transactionRef),
	)
	d.span.SetAttributes(
		attribute.Int("corbie.smtp.context_count", len(d.contexts)),
		attribute.Int("corbie.smtp.egress_task_count", len(d.egressTasks)),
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
			attribute.Int("corbie.smtp.egress_task_count", len(d.egressTasks)),
			attribute.Int("corbie.smtp.suppressed_context_count", d.suppressedContexts),
		))
	}
	logFields := telemetry.AppendMailboxFields([]any{
		"message_ref", d.transactionRef,
		"recipient_count", len(s.acceptedRecipients),
		"context_count", len(d.contexts),
		"egress_task_count", len(d.egressTasks),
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
