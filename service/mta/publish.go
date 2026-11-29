package mta

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	egress "corbie.sh/egresspool"
	db "corbie.sh/store/postgres/gen"
)

const (
	smtpEgressPoolSubjectPrefix = "smtp.egress.pool."
	smtpEgressSmarthostSubject  = "smtp.egress.smarthost"
	s3EgressSubject             = "s3.egress"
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
		sharedPools, err := pools.ListIPPoolsByStreamType(ctx, task.streamType)
		if err != nil {
			return "", fmt.Errorf("list ip pools for stream type %q: %w", task.streamType, err)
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
		paths = append(paths, task.message.GetPayload().GetSpoolKey())
	}
	return paths
}
