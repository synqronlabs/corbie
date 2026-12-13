// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"testing"

	"github.com/stretchr/testify/assert"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

func TestMTAAcceptDedupeIDUsesSourceMessageIDNotTaskID(t *testing.T) {
	first := mtaDedupeTask("task-a", "user@example.test")
	second := mtaDedupeTask("task-b", "user@example.test")

	firstID := mtaAcceptDedupeID("<source@example.net>", first)
	secondID := mtaAcceptDedupeID("<source@example.net>", second)

	assert.Equal(t, firstID, secondID)
}

func TestMTAAcceptDedupeIDSeparatesRecipients(t *testing.T) {
	first := mtaDedupeTask("task-a", "first@example.test")
	second := mtaDedupeTask("task-b", "second@example.test")

	firstID := mtaAcceptDedupeID("<source@example.net>", first)
	secondID := mtaAcceptDedupeID("<source@example.net>", second)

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
