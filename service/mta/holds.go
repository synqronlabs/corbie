package mta

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	mailledger "corbie.sh/ledger"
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
