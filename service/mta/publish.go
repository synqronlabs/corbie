// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
)

const (
	smtpEgressPoolSubjectPrefix = bus.SMTPEgressSubjectPrefix
	s3EgressSubject             = "s3.egress"
)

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
