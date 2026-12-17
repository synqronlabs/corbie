// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"uuid"

	"github.com/synqronlabs/raven/mail"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	egress "corbie.sh/egresspool"
	mailledger "corbie.sh/ledger"
	"corbie.sh/mail/feedbackreport"
	"corbie.sh/mail/smtputf8"
	"corbie.sh/mail/srs"
	"corbie.sh/scratchfs"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

func newForwardingSRSValidator(cfg config.SMTPForwarding) (*srs.Rewriter, error) {
	if strings.TrimSpace(cfg.Domain) == "" {
		return nil, nil
	}
	activeKID := strings.TrimSpace(cfg.SRS.ActiveKID)
	var active []byte
	verification := make([][]byte, 0, len(cfg.SRS.Keys)-1)
	for _, key := range cfg.SRS.Keys {
		secret := []byte(key.Secret)
		if strings.TrimSpace(key.KID) == activeKID {
			active = secret
			continue
		}
		verification = append(verification, secret)
	}
	if len(active) == 0 {
		return nil, fmt.Errorf("smtp mta forwarding SRS active kid %q is not configured", activeKID)
	}
	return srs.New(cfg.Domain, active, verification...)
}

func (s *session) publishSRSReturns(ctx context.Context, copies *scratchCopies, messagePath string, parsedHeaders mail.Headers, acceptedAt time.Time, sizeBytes int64) error {
	raw, err := scratchfs.ReadFile(s.scratchRoot(), messagePath)
	if err != nil {
		return fmt.Errorf("read SRS return message: %w", err)
	}
	report, parseErr := feedbackreport.Parse(raw)
	ret := srsReturnMessage{
		copies:         copies,
		messagePath:    messagePath,
		parsedHeaders:  parsedHeaders,
		acceptedAt:     acceptedAt,
		report:         report,
		parseErr:       parseErr,
		rawFingerprint: sha256.Sum256(raw),
	}
	scopes, taskCounts, err := s.srsReturnScopes(ret)
	if err != nil {
		return err
	}
	reservation, err := s.reserveMessageAndTasksForScopes(ctx, scopes, taskCounts)
	if err != nil {
		return fmt.Errorf("reserve SRS return message and tasks: %w", err)
	}
	defer func() {
		if releaseErr := reservation.Release(context.Background()); releaseErr != nil {
			s.logger.Warn("failed to release smtp mta SRS return rate limit reservation", "err", releaseErr)
		}
	}()
	createdTasks := 0
	for recipientIndex, recipient := range s.acceptedRecipients {
		if recipient.srsReturn == nil {
			return fmt.Errorf("smtp mta SRS return reference is missing")
		}
		inserted, err := s.recordSRSReturn(ctx, ret, recipientIndex, recipient.srsReturn)
		if err != nil {
			return err
		}
		if inserted {
			createdTasks++
		}
	}
	s.metrics.recordAcceptedMessage(ctx, sizeBytes, len(s.acceptedRecipients), len(s.acceptedRecipients))
	s.metrics.recordEgressTaskCount(ctx, "srs_return", createdTasks)
	s.acceptedMessages++
	return nil
}

// srsReturnMessage is a delivery status notification arriving at SRS return addresses: the
// stored message, its parsed report (or why it did not parse), and the message's fingerprint.
type srsReturnMessage struct {
	copies         *scratchCopies
	messagePath    string
	parsedHeaders  mail.Headers
	acceptedAt     time.Time
	report         feedbackreport.ParsedReport
	parseErr       error
	rawFingerprint [sha256.Size]byte
}

// srsReturnScopes returns the rate-limit scope of each listener the return addresses belong to,
// and how many returns each would relay.
func (s *session) srsReturnScopes(ret srsReturnMessage) ([]rateLimitScope, map[uuid.UUID]int, error) {
	scopesByListener := make(map[uuid.UUID]rateLimitScope)
	taskCountsByListener := make(map[uuid.UUID]int)
	for _, recipient := range s.acceptedRecipients {
		if recipient.srsReturn == nil {
			return nil, nil, fmt.Errorf("smtp mta SRS return reference is missing")
		}
		ref := recipient.srsReturn
		scopesByListener[ref.ListenerID] = rateLimitScope{TenantID: ref.TenantID, ListenerID: ref.ListenerID}
		if ret.parseErr == nil && ref.ExternalDsnAllowed && matchingDSNRecipient(ret.report.DSNRecipients, ref.ForwardRecipient) != nil {
			taskCountsByListener[ref.ListenerID]++
		}
	}
	scopes := make([]rateLimitScope, 0, len(scopesByListener))
	for _, scope := range scopesByListener {
		scopes = append(scopes, scope)
	}
	return scopes, taskCountsByListener, nil
}

// srsReturnDisposition decides what happens to the return for one forwarded recipient: it is
// relayed to the original sender only when the report names that recipient and the forward
// allowed external DSNs.
func srsReturnDisposition(ret srsReturnMessage, matching *feedbackreport.DSNRecipient, ref *db.ForwardingSrsRef) string {
	switch {
	case ret.parseErr != nil || len(ret.report.DSNRecipients) == 0:
		return "malformed"
	case matching == nil:
		return "unmatched"
	case !ref.ExternalDsnAllowed:
		return "unauthenticated"
	}
	return "relayed"
}

// recordSRSReturn records the return's receipt and ledger fact for one forwarded recipient and,
// when it is relayed, the stored return's outbox task. It reports whether the receipt was new.
func (s *session) recordSRSReturn(ctx context.Context, ret srsReturnMessage, recipientIndex int, ref *db.ForwardingSrsRef) (bool, error) {
	matching := matchingDSNRecipient(ret.report.DSNRecipients, ref.ForwardRecipient)
	fingerprint := ret.rawFingerprint
	if matching != nil {
		fingerprint = canonicalDSNFingerprint(*matching)
	}
	disposition := srsReturnDisposition(ret, matching, ref)

	returnTaskIDValue := mailledger.DeterministicTaskID(ref.TaskID.String()+fmt.Sprintf("/%x", fingerprint[:]), "smtp", ref.OriginalMailFrom, "srs_return")
	returnTaskID, err := uuid.Parse(returnTaskIDValue)
	if err != nil {
		return false, fmt.Errorf("parse SRS return task id: %w", err)
	}
	dedupe := sha256.Sum256(append(append([]byte(nil), ref.TokenHash...), fingerprint[:]...))
	params := db.InsertSRSReturnReceiptAndOutboxParams{
		TokenHash:          ref.TokenHash,
		MessageFingerprint: fingerprint[:],
		Disposition:        disposition,
		CreateOutbox:       true,
		OutboxID:           returnTaskID,
		OutboxDedupeKey:    dedupe[:],
		OutboxTaskID:       returnTaskID,
	}
	if matching != nil {
		params.SmtpStatusCode = int32(matching.SMTPStatusCode) // #nosec G115 -- SMTP reply codes are 3-digit
		params.EnhancedStatusCode = matching.Status
	}
	if disposition == "relayed" {
		if err := s.prepareSRSReturn(ctx, ret, recipientIndex, ref, returnTaskID, &params); err != nil {
			return false, err
		}
	}
	signalType := forwardingDSNSignalType(matching)
	if disposition != "relayed" {
		signalType = disposition
	}
	event, err := mailledger.ForwardingDSNReceivedEvent(mailledger.ForwardingDSN{
		TenantID:        ref.TenantID.String(),
		ListenerID:      ref.ListenerID.String(),
		TaskID:          ref.TaskID.String(),
		MessageRef:      ref.MessageRef,
		RecipientDomain: telemetry.MailboxDomain(ref.ForwardRecipient),
		SignalType:      signalType,
		SMTPStatus:      uint32(params.SmtpStatusCode), // #nosec G115 -- SMTP reply codes are 3-digit
		EnhancedStatus:  params.EnhancedStatusCode,
		Fingerprint:     fingerprint[:],
		Relayed:         disposition == "relayed",
	}, ret.acceptedAt)
	if err != nil {
		return false, err
	}
	ledgerData, err := proto.Marshal(event)
	if err != nil {
		return false, fmt.Errorf("encode forwarding DSN ledger event: %w", err)
	}
	params.LedgerEventPayload = ledgerData
	params.OutboxTraceparent = telemetry.Traceparent(ctx)
	// A stored return whose receipt already existed, or failed to write, expires with the
	// spool's maximum age.
	inserted, err := s.routes.InsertSRSReturnReceiptAndOutbox(ctx, params)
	if err != nil {
		return false, fmt.Errorf("persist SRS return receipt and outbox task: %w", err)
	}
	return inserted, nil
}

// prepareSRSReturn builds the return to the original sender, stores and signs it, and puts its
// task in params' outbox fields; the outbox publishes it.
func (s *session) prepareSRSReturn(ctx context.Context, ret srsReturnMessage, recipientIndex int, ref *db.ForwardingSrsRef, returnTaskID uuid.UUID, params *db.InsertSRSReturnReceiptAndOutboxParams) error {
	input := mtaTaskInput{
		acceptedAt:      ret.acceptedAt,
		scratchDir:      s.scratchRoot(),
		sessionID:       fmt.Sprintf("%s-%d", s.sessionID, recipientIndex),
		sourceMessageID: returnTaskID.String(),
		messagePath:     ret.messagePath,
		mailFrom:        "<>",
		recipient: acceptedRecipient{
			address: ref.OriginalMailFrom,
			route: db.InboundRoute{
				TenantID:      ref.TenantID,
				MtaListenerID: ref.ListenerID,
			},
		},
		listener: db.Listener{
			ID:         ref.ListenerID,
			StreamType: egress.StreamTypeSystem,
		},
		bodyType:       s.bodyType,
		requiresUTF8:   smtputf8.Requires("<>", []string{ref.OriginalMailFrom}, ret.parsedHeaders.ToRaw()),
		requireTLS:     s.requireTLS,
		terminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_SRS_RETURN,
		copies:         ret.copies,
	}
	task, err := buildSRSReturnTask(input, returnTaskID.String(), ref.TaskID.String(), ref.MessageRef)
	if err != nil {
		return err
	}
	subject, taskData, err := s.prepareGenerated(ctx, ret.copies, task, returnTaskID.String())
	if err != nil {
		return err
	}
	params.OutboxSubject = subject
	params.OutboxTaskPayload = taskData
	return nil
}

func buildSRSReturnTask(input mtaTaskInput, taskID, correlationTaskID, messageRef string) (egressPublishTask, error) {
	if err := input.validate(); err != nil {
		return egressPublishTask{}, err
	}
	payload, err := input.payload(taskID)
	if err != nil {
		return egressPublishTask{}, err
	}
	delivery := &smtpDelivery{terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_SRS_RETURN}
	target, err := delivery.deliveryTarget()
	if err != nil {
		return egressPublishTask{}, err
	}
	task := &events.SmtpEgressTask{
		Metadata:       input.metadata(taskID),
		Payload:        payload,
		DeliveryTarget: target,
		SigningPolicy:  events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PASSTHROUGH,
	}
	task.Metadata.CorrelationTaskId = &correlationTaskID
	task.Metadata.MessageRef = messageRef
	return newSMTPPublishTask(task, delivery, input.listener.StreamType), nil
}

func matchingDSNRecipient(recipients []feedbackreport.DSNRecipient, expected string) *feedbackreport.DSNRecipient {
	// A forwarding task has exactly one envelope recipient. Relaying a report
	// with additional recipient blocks could disclose unrelated addresses.
	if len(recipients) != 1 {
		return nil
	}
	finalMatches := strings.EqualFold(dsnRecipientAddress(recipients[0].FinalRecipient), strings.TrimSpace(expected))
	originalMatches := strings.EqualFold(dsnRecipientAddress(recipients[0].OriginalRecipient), strings.TrimSpace(expected))
	if !finalMatches && !originalMatches {
		return nil
	}
	return &recipients[0]
}

func dsnRecipientAddress(value string) string {
	value = strings.TrimSpace(value)
	if _, address, ok := strings.Cut(value, ";"); ok {
		return strings.TrimSpace(address)
	}
	return value
}

func canonicalDSNFingerprint(recipient feedbackreport.DSNRecipient) [sha256.Size]byte {
	canonical := strings.Join([]string{
		strings.ToLower(strings.TrimSpace(recipient.OriginalRecipient)),
		strings.ToLower(strings.TrimSpace(recipient.FinalRecipient)),
		strings.ToLower(strings.TrimSpace(recipient.Action)),
		strings.TrimSpace(recipient.Status),
		strings.ToLower(strings.TrimSpace(recipient.RemoteMTA)),
		strings.TrimSpace(recipient.DiagnosticCode),
		strings.TrimSpace(recipient.OriginalEnvelopeID),
	}, "\x00")
	return sha256.Sum256([]byte(canonical))
}

func forwardingDSNSignalType(recipient *feedbackreport.DSNRecipient) string {
	if recipient == nil {
		return "forwarding_dsn"
	}
	switch strings.ToLower(strings.TrimSpace(recipient.Action)) {
	case "delayed":
		return "delayed"
	case "delivered", "relayed", "expanded":
		return "delivered"
	}
	if strings.HasPrefix(strings.TrimSpace(recipient.Status), "5.7.") {
		return "policy_violation"
	}
	return "hard_bounce"
}
