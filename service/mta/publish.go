package mta

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	ledger "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	egress "corbie.sh/egresspool"
	mailledger "corbie.sh/ledger"
	db "corbie.sh/store/postgres/gen"
)

const (
	smtpEgressPoolSubjectPrefix = "smtp.egress.pool."
	smtpEgressSmarthostSubject  = "smtp.egress.smarthost"
	s3EgressSubject             = "s3.egress"
	ipPoolTypeShared            = "shared"
)

type ipPoolQuerier interface {
	ListIPPoolsByStreamType(ctx context.Context, streamType string) ([]db.IpPool, error)
}

type egressTaskMessage interface {
	proto.Message
	GetPayload() *events.Payload
}

type egressPublishTask struct {
	subject      string
	message      egressTaskMessage
	smtpDelivery *smtpDelivery
	streamType   string
}

func newEgressPublishTask(subject string, message egressTaskMessage) egressPublishTask {
	return egressPublishTask{subject: subject, message: message}
}

func newSMTPPublishTask(message *events.SmtpEgressTask, delivery *smtpDelivery, streamType string) egressPublishTask {
	return egressPublishTask{message: message, smtpDelivery: delivery, streamType: streamType}
}

func publishEgressTasks(ctx context.Context, pub messaging.Publisher, pools ipPoolQuerier, tasks []egressPublishTask, sourceMessageID string) (int, error) {
	ctx, span := otel.Tracer(instrumentationName).Start(
		ctx,
		"smtp.mta.publish_egress_tasks",
		trace.WithAttributes(attribute.Int("corbie.smtp.egress_task_count", len(tasks))),
	)
	defer span.End()

	if len(tasks) == 0 {
		return 0, nil
	}
	if pub == nil {
		wrappedErr := fmt.Errorf("smtp mta egress publisher is nil")
		recordSpanError(span, wrappedErr)
		return 0, wrappedErr
	}

	// Subjects are resolved for every task before anything is published, so a
	// routing error publishes nothing.
	subjects := make([]string, len(tasks))
	for index, task := range tasks {
		if task.message == nil {
			wrappedErr := fmt.Errorf("smtp mta egress task at index %d is nil", index)
			span.SetAttributes(attribute.Int("corbie.smtp.published_task_count", 0))
			recordSpanError(span, wrappedErr)
			return 0, wrappedErr
		}
		subject, err := publishSubjectForTask(ctx, pools, task)
		if err != nil {
			span.SetAttributes(attribute.Int("corbie.smtp.published_task_count", 0))
			recordSpanError(span, err)
			return 0, err
		}
		subjects[index] = subject
	}

	// published counts egress tasks whose message JetStream accepted. A task
	// stays counted when its task-created ledger fact fails, because the egress
	// consumer will still process it. Tasks publish concurrently; each task's
	// ledger fact still follows its own task.
	var published atomic.Int32
	err := messaging.PublishConcurrently(ctx, len(tasks), func(ctx context.Context, index int) error {
		task, subject := tasks[index], subjects[index]
		// A deterministic task ID means a duplicate conflict is a peer producer
		// storing the identical task, so the task is queued either way.
		if err := pub.Publish(ctx, subject, task.message, messaging.WithMessageID(mtaPublishDedupeID(sourceMessageID, subject, task.message))); err != nil && !messaging.IsDuplicateMessageConflict(err) {
			return fmt.Errorf("publish egress task to %q: %w", subject, err)
		}
		published.Add(1)
		if err := publishTaskCreatedLedger(ctx, pub, task.message, sourceMessageID); err != nil {
			return fmt.Errorf("publish mail ledger task-created event for %q: %w", subject, err)
		}
		return nil
	})
	span.SetAttributes(attribute.Int("corbie.smtp.published_task_count", int(published.Load())))
	if err != nil {
		recordSpanError(span, err)
		return int(published.Load()), err
	}
	return int(published.Load()), nil
}

func publishTaskCreatedLedger(ctx context.Context, pub messaging.Publisher, msg egressTaskMessage, _ string) error {
	switch task := msg.(type) {
	case *events.SmtpEgressTask:
		return mailledger.PublishTaskCreated(ctx, pub, ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP, mailledger.SourceSMTPMTA, task, task.GetMetadata().GetMessageRef())
	case *events.S3EgressTask:
		return mailledger.PublishTaskCreated(ctx, pub, ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_S3, mailledger.SourceSMTPMTA, task, task.GetMetadata().GetMessageRef())
	default:
		return fmt.Errorf("unsupported egress task type %T", msg)
	}
}

func mtaPublishDedupeID(sourceMessageID, subject string, msg egressTaskMessage) string {
	source := strings.TrimSpace(sourceMessageID)
	if msg == nil {
		return messaging.DedupeMessageID("smtp-mta", source, subject)
	}
	metadata := egressTaskMetadata(msg)
	if source == "" && metadata != nil {
		source = metadata.GetTaskId()
	}
	return messaging.DedupeMessageID(
		"smtp-mta",
		source,
		subject,
		string(proto.MessageName(msg)),
		metadata.GetTenantId(),
		metadata.GetListenerId(),
		egressMessageRecipient(msg),
		metadata.GetRoutingDecision().GetTerminalAction().String(),
	)
}

func egressTaskMetadata(msg egressTaskMessage) *events.EgressMetadata {
	switch task := msg.(type) {
	case *events.SmtpEgressTask:
		return task.GetMetadata()
	case *events.S3EgressTask:
		return task.GetMetadata()
	default:
		return nil
	}
}

func egressMessageRecipient(msg egressTaskMessage) string {
	if msg == nil || msg.GetPayload() == nil {
		return ""
	}
	rcptTo := msg.GetPayload().GetEnvelope().GetRcptTo()
	if len(rcptTo) == 0 {
		return ""
	}
	return rcptTo[0].GetAddress()
}

func publishSubjectForTask(ctx context.Context, pools ipPoolQuerier, task egressPublishTask) (string, error) {
	if strings.TrimSpace(task.subject) != "" {
		return task.subject, nil
	}
	if task.smtpDelivery == nil {
		return "", fmt.Errorf("smtp mta egress task is missing publish routing")
	}
	if task.message == nil {
		return "", fmt.Errorf("smtp mta egress task is nil")
	}

	smtpTask, ok := task.message.(*events.SmtpEgressTask)
	if !ok {
		return "", fmt.Errorf("smtp mta publish routing requires SmtpEgressTask, got %T", task.message)
	}

	switch task.smtpDelivery.terminalActionType {
	case events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY:
		if strings.TrimSpace(task.smtpDelivery.poolID) != "" {
			poolID, err := uuid.Parse(task.smtpDelivery.poolID)
			if err != nil {
				return "", fmt.Errorf("parse dedicated pool id %q: %w", task.smtpDelivery.poolID, err)
			}
			return smtpEgressPoolSubjectPrefix + poolID.String(), nil
		}
		return smtpEgressSmarthostSubject, nil
	case events.TerminalActionType_TERMINAL_ACTION_TYPE_SMTP_FORWARD,
		events.TerminalActionType_TERMINAL_ACTION_TYPE_AUTO_REPLY,
		events.TerminalActionType_TERMINAL_ACTION_TYPE_SRS_RETURN:
		if pools == nil {
			return "", fmt.Errorf("smtp mta ip pool querier is nil")
		}
		allPools, err := pools.ListIPPoolsByStreamType(ctx, task.streamType)
		if err != nil {
			return "", fmt.Errorf("list ip pools for stream type %q: %w", task.streamType, err)
		}
		sharedPools := make([]db.IpPool, 0, len(allPools))
		for _, pool := range allPools {
			if pool.PoolType == ipPoolTypeShared {
				sharedPools = append(sharedPools, pool)
			}
		}
		recipient := egressTaskRecipient(smtpTask)
		selectedPool, err := egress.SelectIPPool(recipient, task.streamType, sharedPools)
		if err != nil {
			return "", fmt.Errorf("select shared pool for recipient %q: %w", recipient, err)
		}
		return smtpEgressPoolSubjectPrefix + selectedPool.ID.String(), nil
	default:
		return "", fmt.Errorf("no subject routing for terminal action type %v", task.smtpDelivery.terminalActionType)
	}
}

func egressTaskRecipient(task *events.SmtpEgressTask) string {
	rcptTo := task.GetPayload().GetEnvelope().GetRcptTo()
	if len(rcptTo) == 0 {
		return ""
	}
	return rcptTo[0].GetAddress()
}

func spoolPathsForTasks(tasks []egressPublishTask) []string {
	paths := make([]string, 0, len(tasks))
	for _, task := range tasks {
		if task.message == nil || task.message.GetPayload() == nil {
			continue
		}
		paths = append(paths, task.message.GetPayload().GetSpoolPath())
	}
	return paths
}
