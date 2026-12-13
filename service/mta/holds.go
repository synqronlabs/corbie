// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	mailledger "corbie.sh/ledger"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/systemmail"
	"corbie.sh/telemetry"
)

// The ledger's suppression reasons for a held workspace's tasks name the hold, not whoever set it
// (core/docs/design/delivery.md, "Accepting a message").
const (
	holdReasonAccess       = "access_hold"
	holdReasonOutbound     = "outbound_hold"
	suppressionScopeTenant = "tenant"
)

// withholdOutbound splits off the outbound SMTP tasks of workspaces under an outbound hold. mta
// still accepts their inbound mail, and archive tasks still run, but nothing is sent for them: a
// held workspace queues nothing, so a release takes effect on the next message.
func (s *session) withholdOutbound(ctx context.Context, tasks []egressPublishTask) (kept, withheld []egressPublishTask, err error) {
	held := make(map[uuid.UUID]bool)
	for _, task := range tasks {
		smtp, ok := task.message.(*events.SmtpEgressTask)
		if !ok {
			kept = append(kept, task)
			continue
		}
		tenantID, err := uuid.Parse(smtp.GetMetadata().GetTenantId())
		if err != nil {
			return nil, nil, fmt.Errorf("parse task tenant ID: %w", err)
		}
		outbound, seen := held[tenantID]
		if !seen {
			if outbound, err = s.outboundHeld(ctx, tenantID); err != nil {
				return nil, nil, err
			}
			held[tenantID] = outbound
			if outbound {
				s.notifyInboundStored(ctx, tenantID)
			}
		}
		if outbound {
			withheld = append(withheld, task)
		} else {
			kept = append(kept, task)
		}
	}
	return kept, withheld, nil
}

func (s *session) outboundHeld(ctx context.Context, tenantID uuid.UUID) (bool, error) {
	if s.tenantState == nil {
		return false, nil
	}
	holds, err := s.tenantState.GetTenantHolds(ctx, tenantID)
	if err != nil {
		return false, fmt.Errorf("read tenant holds: %w", err)
	}
	return holds.Outbound, nil
}

// notifyInboundStored queues one notice per owner for the current outbound hold. The queue's
// (kind, dedupe_key) uniqueness makes it once per hold and owner however many messages arrive; a
// failure is logged and never fails acceptance, because the notice is not the message's business.
func (s *session) notifyInboundStored(ctx context.Context, tenantID uuid.UUID) {
	if s.tenantState == nil {
		return
	}
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	hold, err := s.tenantState.GetTenantOutboundHoldSince(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		logger.WarnContext(ctx, "read outbound hold for owner notice failed", "tenant_id", tenantID, "err", err)
		return
	}
	owners, err := s.tenantState.ListActiveWorkspaceOwnerEmails(ctx, tenantID)
	if err != nil {
		logger.WarnContext(ctx, "list workspace owners for notice failed", "tenant_id", tenantID, "err", err)
		return
	}
	heldSince := hold.Since.Time.UTC().Format(time.RFC3339)
	payload, err := json.Marshal(systemmail.InboundStoredMessage{
		WorkspaceName: hold.Slug, HeldSince: heldSince,
	})
	if err != nil {
		logger.WarnContext(ctx, "encode inbound-stored notice failed", "tenant_id", tenantID, "err", err)
		return
	}
	resourceType, resourceID := "tenant", tenantID.String()
	slug := hold.Slug
	for _, owner := range owners {
		_, err := s.tenantState.EnqueueSystemMailJob(ctx, db.EnqueueSystemMailJobParams{
			Kind:         string(systemmail.KindInboundStored),
			DedupeKey:    fmt.Sprintf("inbound_stored:%s:%d:%s", tenantID, hold.Since.Time.Unix(), owner.Email),
			TenantID:     &tenantID,
			TenantSlug:   &slug,
			Recipient:    owner.Email,
			Payload:      payload,
			ResourceType: &resourceType,
			ResourceID:   &resourceID,
			MaxAttempts:  5,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			logger.WarnContext(ctx, "queue inbound-stored notice failed", "tenant_id", tenantID, "err", err)
		}
	}
}

// recordWithheld records each withheld task in the ledger as created and then suppressed by the
// outbound hold, so the ledger shows what the hold stopped. Both facts are required.
func recordWithheld(ctx context.Context, pub messaging.Publisher, tasks []egressPublishTask, occurredAt time.Time) error {
	for _, task := range tasks {
		smtp, ok := task.message.(*events.SmtpEgressTask)
		if !ok {
			continue
		}
		channel := events.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP
		if err := mailledger.PublishTaskCreated(ctx, pub, channel, mailledger.SourceSMTPMTA, smtp, smtp.GetMetadata().GetMessageRef()); err != nil {
			return fmt.Errorf("publish withheld task-created event: %w", err)
		}
		event, err := mailledger.ExecutionEvent(mailledger.ExecutionInput{
			Channel:           channel,
			EventType:         events.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED,
			SourceService:     mailledger.SourceSMTPMTA,
			Task:              smtp,
			SuppressionScope:  suppressionScopeTenant,
			SuppressionReason: holdReasonOutbound,
			OccurredAt:        occurredAt,
		})
		if err != nil {
			return fmt.Errorf("build withheld task suppression event: %w", err)
		}
		if err := mailledger.PublishEvent(ctx, pub, event); err != nil {
			return fmt.Errorf("publish withheld task suppression event: %w", err)
		}
	}
	return nil
}
