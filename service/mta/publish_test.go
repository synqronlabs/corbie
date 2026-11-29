package mta

import (
	"testing"

	"github.com/stretchr/testify/assert"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

func TestMTAPublishDedupeIDUsesSourceMessageIDNotTaskID(t *testing.T) {
	first := mtaDedupeTask("task-a", "user@example.test")
	second := mtaDedupeTask("task-b", "user@example.test")

	firstID := mtaPublishDedupeID("<source@example.net>", smtpEgressSmarthostSubject, first)
	secondID := mtaPublishDedupeID("<source@example.net>", smtpEgressSmarthostSubject, second)

	assert.Equal(t, firstID, secondID)
}

func TestMTAPublishDedupeIDSeparatesRecipients(t *testing.T) {
	first := mtaDedupeTask("task-a", "first@example.test")
	second := mtaDedupeTask("task-b", "second@example.test")

	firstID := mtaPublishDedupeID("<source@example.net>", smtpEgressSmarthostSubject, first)
	secondID := mtaPublishDedupeID("<source@example.net>", smtpEgressSmarthostSubject, second)

	assert.NotEqual(t, firstID, secondID)
}

func mtaDedupeTask(taskID, recipient string) *events.SmtpEgressTask {
	return &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{
			TaskId:     taskID,
			TenantId:   "tenant-a",
			ListenerId: "listener-a",
			RoutingDecision: &events.RoutingDecision{
				TerminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY,
			},
		},
		Payload: &events.Payload{
			Envelope: &events.Envelope{
				RcptTo: []*events.Recipient{{Address: recipient}},
			},
		},
	}
}
