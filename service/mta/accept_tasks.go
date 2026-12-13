// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"uuid"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/egresspool"
	"corbie.sh/store/spool"
)

// messageAcceptor stores a message and publishes its tasks, or only prepares them for an outbox to
// publish. *accept.Acceptor implements it.
type messageAcceptor interface {
	Accept(ctx context.Context, msg accept.Message, tasks []*accept.Task) (accept.Result, error)
	Prepare(ctx context.Context, msg accept.Message, tasks []*accept.Task) (*accept.Prepared, error)
}

// acceptEgressTasks accepts every prepared copy with the tasks that carry it, and returns how many
// tasks were accepted. A copy no task carries is stored only when an accepted event links to it;
// otherwise, as for a copy only withheld tasks carried, nothing needs it. Any error leaves the transaction unaccepted: the client retries, and the dedupe ID
// keeps a retried copy's tasks from being queued twice.
func acceptEgressTasks(ctx context.Context, acceptor messageAcceptor, copies *scratchCopies, tasks []egressPublishTask, transactionRef string) (int, int, error) {
	ctx, span := otel.Tracer(instrumentationName).Start(ctx, "smtp.mta.accept_egress_tasks",
		trace.WithAttributes(attribute.Int("corbie.smtp.egress_task_count", len(tasks))))
	defer span.End()
	if acceptor == nil {
		return 0, 0, errors.New("smtp mta acceptor is nil")
	}
	grouped, err := tasksByCopy(copies, tasks, transactionRef)
	if err != nil {
		recordSpanError(span, err)
		return 0, 0, err
	}
	accepted, suppressed := 0, 0
	for _, prepared := range copies.pending() {
		copyTasks := grouped[prepared]
		if len(copyTasks) == 0 && !prepared.linked {
			continue
		}
		result, err := acceptor.Accept(ctx, accept.Message{
			TenantID:   prepared.tenantID,
			MessageID:  prepared.messageID,
			AcceptedAt: copies.acceptedAt,
			Path:       prepared.path,
		}, copyTasks)
		if err != nil {
			span.SetAttributes(attribute.Int("corbie.smtp.published_task_count", accepted))
			recordSpanError(span, err)
			return accepted, suppressed, err
		}
		prepared.object = result.Object
		accepted += len(copyTasks) - len(result.Suppressed)
		suppressed += len(result.Suppressed)
	}
	span.SetAttributes(
		attribute.Int("corbie.smtp.published_task_count", accepted),
		attribute.Int("corbie.smtp.suppressed_task_count", suppressed),
	)
	return accepted, suppressed, nil
}

// tasksByCopy groups the tasks by the prepared copy their payload names.
func tasksByCopy(copies *scratchCopies, tasks []egressPublishTask, transactionRef string) (map[*scratchCopy][]*accept.Task, error) {
	grouped := make(map[*scratchCopy][]*accept.Task, len(tasks))
	for i, task := range tasks {
		if task.message == nil || task.message.GetPayload() == nil {
			return nil, fmt.Errorf("smtp mta egress task at index %d is nil", i)
		}
		prepared, ok := copies.byPath(task.message.GetPayload().GetSpoolKey())
		if !ok {
			return nil, fmt.Errorf("smtp mta egress task at index %d has no prepared copy", i)
		}
		acceptTask, err := toAcceptTask(task, transactionRef)
		if err != nil {
			return nil, err
		}
		grouped[prepared] = append(grouped[prepared], acceptTask)
	}
	return grouped, nil
}

// toAcceptTask maps a built task onto the accept path. Outbound SMTP goes to the pool accept
// chooses for it; S3 archive tasks, smarthost relays, and relays bound to a pool keep their subject.
func toAcceptTask(task egressPublishTask, transactionRef string) (*accept.Task, error) {
	message, ok := task.message.(accept.TaskMessage)
	if !ok {
		return nil, fmt.Errorf("smtp mta egress task %T has no metadata", task.message)
	}
	out := &accept.Task{Message: message, DedupeID: mtaAcceptDedupeID(transactionRef, message)}
	switch msg := task.message.(type) {
	case *events.SmtpEgressTask:
		out.Channel = events.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP
		return out, routeSMTPTask(out, task, msg)
	case *events.S3EgressTask:
		out.Channel = events.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_S3
		out.Subject = strings.TrimSpace(task.subject)
		if out.Subject == "" {
			return nil, errors.New("smtp mta S3 task has no subject")
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported egress task type %T", task.message)
	}
}

func routeSMTPTask(out *accept.Task, task egressPublishTask, msg *events.SmtpEgressTask) error {
	if task.smtpDelivery == nil {
		return errors.New("smtp mta egress task is missing publish routing")
	}
	switch task.smtpDelivery.terminalActionType {
	case events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY:
		if poolID := strings.TrimSpace(task.smtpDelivery.poolID); poolID != "" {
			parsed, err := uuid.Parse(poolID)
			if err != nil {
				return fmt.Errorf("parse dedicated pool id %q: %w", poolID, err)
			}
			out.Subject = messaging.SMTPEgressSubjectPrefix + parsed.String()
			return nil
		}
		// Any other relay goes to a relay pool's agents (core/docs/design/delivery.md, "Smarthost
		// relays").
		out.Outbound = &accept.Outbound{StreamType: egresspool.StreamTypeRelay, Recipient: egressTaskRecipient(msg)}
		return nil
	case events.TerminalActionType_TERMINAL_ACTION_TYPE_SMTP_FORWARD,
		events.TerminalActionType_TERMINAL_ACTION_TYPE_AUTO_REPLY,
		events.TerminalActionType_TERMINAL_ACTION_TYPE_SRS_RETURN:
		out.Outbound = &accept.Outbound{StreamType: task.streamType, Recipient: egressTaskRecipient(msg)}
		return nil
	default:
		return fmt.Errorf("no subject routing for terminal action type %v", task.smtpDelivery.terminalActionType)
	}
}

// mtaAcceptDedupeID is a task's JetStream message ID: the transaction, the task's kind and owner,
// its recipient, and its terminal action. It names no subject, because accept chooses the pool.
func mtaAcceptDedupeID(transactionRef string, msg accept.TaskMessage) string {
	source := strings.TrimSpace(transactionRef)
	metadata := msg.GetMetadata()
	if source == "" {
		source = metadata.GetTaskId()
	}
	return messaging.DedupeMessageID(
		"smtp-mta",
		source,
		string(proto.MessageName(msg)),
		metadata.GetTenantId(),
		metadata.GetListenerId(),
		egressMessageRecipient(msg),
		metadata.GetRoutingDecision().GetTerminalAction().String(),
	)
}

// prepareGenerated signs and stores a task mta generated, and returns its subject and its encoded
// message for the outbox to publish.
func (s *session) prepareGenerated(ctx context.Context, copies *scratchCopies, task egressPublishTask, dedupeSource string) (string, []byte, error) {
	if s.acceptor == nil {
		return "", nil, errors.New("smtp mta acceptor is nil")
	}
	prepared, ok := copies.byPath(task.message.GetPayload().GetSpoolKey())
	if !ok {
		return "", nil, errors.New("smtp mta generated task has no prepared copy")
	}
	acceptTask, err := toAcceptTask(task, dedupeSource)
	if err != nil {
		return "", nil, err
	}
	result, err := s.acceptor.Prepare(ctx, accept.Message{
		TenantID: prepared.tenantID, MessageID: prepared.messageID, AcceptedAt: copies.acceptedAt, Path: prepared.path,
	}, []*accept.Task{acceptTask})
	if err != nil {
		return "", nil, fmt.Errorf("prepare generated task: %w", err)
	}
	encoded, err := proto.Marshal(acceptTask.Message)
	if err != nil {
		return "", nil, fmt.Errorf("encode generated task: %w", err)
	}
	return result.Subject(0), encoded, nil
}

// storedPayload points payload at the object its copy was stored as.
func storedPayload(payload *events.Payload, object spool.Object) *events.Payload {
	payload.SpoolKey = object.Key
	payload.SizeBytes = object.Size
	payload.Sha256 = object.SHA256
	return payload
}
