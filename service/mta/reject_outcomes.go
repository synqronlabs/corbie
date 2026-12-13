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

	ledger "corbie.sh/api/proto/gen/corbie/v1"
	mailledger "corbie.sh/ledger"
	"corbie.sh/routing/actionvalidation"
	"corbie.sh/scratchfs"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

func (s *session) persistRejectOutcomes(ctx context.Context, contexts []recipientContext, messageRef, messagePath, disposition string) error {
	raw, err := scratchfs.ReadFile(s.scratchRoot(), messagePath)
	if err != nil {
		return fmt.Errorf("read message for reject outcome: %w", err)
	}
	fingerprint := sha256.Sum256(raw)
	for ordinal, recipientContext := range contexts {
		if recipientContext.decision.TerminalAction != actionReject {
			continue
		}
		payload, err := actionvalidation.DecodePayload[actionvalidation.RejectPayload](actionReject, recipientContext.decision.TerminalActionPayload)
		if err != nil {
			return fmt.Errorf("decode reject audit payload: %w", err)
		}
		smtpErr := recipientContext.decision.SMTPResponse
		if smtpErr == nil {
			return fmt.Errorf("reject decision for listener %s has no SMTP response", recipientContext.listener.ID)
		}
		idValue := mailledger.DeterministicTaskID(
			fmt.Sprintf("%s/%x", s.sessionID, fingerprint[:]),
			"mta-recipient-outcome",
			recipientContext.listener.ID.String(),
			fmt.Sprintf("%d/%s", ordinal, disposition),
		)
		id, err := uuid.Parse(idValue)
		if err != nil {
			return fmt.Errorf("parse reject outcome id: %w", err)
		}
		var revisionID *uuid.UUID
		if id := recipientContext.decision.scriptRevisionID(); id != uuid.Nil() {
			revisionID = &id
		}
		_, err = s.routes.UpsertMTARecipientOutcome(ctx, db.UpsertMTARecipientOutcomeParams{
			ID:                  id,
			TenantID:            recipientContext.recipient.route.TenantID,
			ListenerID:          recipientContext.listener.ID,
			MessageRef:          strings.TrimSpace(messageRef),
			RecipientOrdinal:    int32(ordinal),
			RecipientDomain:     telemetry.MailboxDomain(recipientContext.recipient.address),
			ScriptRevisionID:    revisionID,
			UsedListenerDefault: recipientContext.decision.UsedListenerDefault,
			TerminalAction:      actionReject,
			Disposition:         disposition,
			SmtpStatusCode:      int32(smtpErr.Code), // #nosec G115 -- SMTP reply codes are 3-digit
			EnhancedStatusCode:  fmt.Sprintf("%d.%d.%d", smtpErr.EnhancedCode[0], smtpErr.EnhancedCode[1], smtpErr.EnhancedCode[2]),
			AuditReason:         strings.TrimSpace(payload.AuditReason),
		})
		if err != nil {
			return fmt.Errorf("persist reject outcome for listener %s: %w", recipientContext.listener.ID, err)
		}
		event := &ledger.MailEvent{
			EventId:            id.String(),
			OccurredAtUnixMs:   time.Now().UTC().UnixMilli(),
			SchemaVersion:      mailledger.SchemaVersion,
			EventType:          ledger.MailEventType_MAIL_EVENT_TYPE_MESSAGE_RECIPIENT_REJECTED,
			SourceService:      mailledger.SourceSMTPMTA,
			TenantId:           recipientContext.recipient.route.TenantID.String(),
			ListenerId:         recipientContext.listener.ID.String(),
			Direction:          ledger.MailDirection_MAIL_DIRECTION_INBOUND,
			StreamType:         ledgerStreamType(recipientContext.listener.StreamType),
			MessageRef:         strings.TrimSpace(messageRef),
			RecipientDomain:    telemetry.MailboxDomain(recipientContext.recipient.address),
			SmtpStatusCode:     uint32(smtpErr.Code), // #nosec G115 -- SMTP reply codes are 3-digit
			EnhancedStatusCode: fmt.Sprintf("%d.%d.%d", smtpErr.EnhancedCode[0], smtpErr.EnhancedCode[1], smtpErr.EnhancedCode[2]),
			SuppressionScope:   disposition,
			SuppressionReason:  strings.TrimSpace(payload.AuditReason),
		}
		if err := mailledger.PublishEvent(ctx, s.publisher, event); err != nil {
			s.logger.WarnContext(ctx, "failed to publish reject outcome ledger event",
				"listener_id", recipientContext.listener.ID,
				"outcome_id", id,
				"err", err,
			)
		}
	}
	return nil
}

func ledgerStreamType(value string) ledger.MailStreamType {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "transactional":
		return ledger.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL
	case "marketing":
		return ledger.MailStreamType_MAIL_STREAM_TYPE_MARKETING
	case "system":
		return ledger.MailStreamType_MAIL_STREAM_TYPE_SYSTEM
	default:
		return ledger.MailStreamType_MAIL_STREAM_TYPE_UNSPECIFIED
	}
}
