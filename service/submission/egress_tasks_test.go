// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	mailpolicy "corbie.sh/routing/policy"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

// writeTestBodyFile streams body into a spool-root temp file and registers
// cleanup. Returns the absolute path to the written file.
func writeTestBodyFile(t *testing.T, spoolRoot string, body []byte) string {
	t.Helper()
	bodyPath, _, _, err := streamBodyToSpool(spoolRoot, "body.tmp", bytes.NewReader(body))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.Remove(bodyPath)) })
	return bodyPath
}

func TestResolveSubmissionTerminalActionDeliverDedicated(t *testing.T) {
	poolID := uuid.New()

	result, err := resolveTerminalAction(routingDecision{
		TerminalAction:        actionDeliverDedicated,
		TerminalActionPayload: []byte(`{"pool_id":"` + poolID.String() + `"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, "queued", result.disposition)
	require.NotNil(t, result.smtpDelivery)
	assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER_DEDICATED, result.smtpDelivery.terminalActionType)
	assert.Equal(t, poolID.String(), result.smtpDelivery.poolID)
	assert.Empty(t, result.smtpDelivery.relayRef)
	assert.False(t, result.smtpDelivery.sharedPools)
	assert.Nil(t, result.smtpError)
}

func TestResolveSubmissionTerminalActionDeliver(t *testing.T) {
	result, err := resolveTerminalAction(routingDecision{
		TerminalAction:        actionDeliver,
		TerminalActionPayload: []byte(`{}`),
	})
	require.NoError(t, err)
	assert.Equal(t, "queued", result.disposition)
	require.NotNil(t, result.smtpDelivery)
	assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER, result.smtpDelivery.terminalActionType)
	assert.Empty(t, result.smtpDelivery.poolID)
	assert.Empty(t, result.smtpDelivery.relayRef)
	assert.Nil(t, result.smtpError)
}

func TestResolveSubmissionTerminalActionSharedDeliver(t *testing.T) {
	result, err := resolveTerminalAction(routingDecision{
		TerminalAction:        actionDeliver,
		TerminalActionPayload: []byte(`{"shared_pools":true}`),
	})
	require.NoError(t, err)
	require.NotNil(t, result.smtpDelivery)
	assert.True(t, result.smtpDelivery.sharedPools)
}

func TestResolveSubmissionTerminalActionSmarthostRelay(t *testing.T) {
	result, err := resolveTerminalAction(routingDecision{
		TerminalAction:        actionSmarthostRelay,
		TerminalActionPayload: []byte(`{"relay_ref":"default"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, "queued", result.disposition)
	require.NotNil(t, result.smtpDelivery)
	assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY, result.smtpDelivery.terminalActionType)
	assert.Equal(t, "default", result.smtpDelivery.relayRef)
	assert.Empty(t, result.smtpDelivery.poolID)
	assert.Nil(t, result.smtpError)
}

func TestResolveSubmissionTerminalActionSmarthostRelayWithPool(t *testing.T) {
	poolID := uuid.New()

	result, err := resolveTerminalAction(routingDecision{
		TerminalAction:        actionSmarthostRelay,
		TerminalActionPayload: []byte(`{"relay_ref":"default","pool_id":"` + poolID.String() + `"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, "queued", result.disposition)
	require.NotNil(t, result.smtpDelivery)
	assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY, result.smtpDelivery.terminalActionType)
	assert.Equal(t, "default", result.smtpDelivery.relayRef)
	assert.Equal(t, poolID.String(), result.smtpDelivery.poolID)
	assert.Nil(t, result.smtpError)
}

func TestBuildSubmissionEgressTasksCreatesOneTaskPerRecipient(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	ruleID := uuid.New()
	acceptedAt := time.Date(2026, time.April, 26, 15, 4, 5, 0, time.UTC)
	body := []byte("hello\r\n")
	spoolRoot := t.TempDir()
	headers := mail.Headers{
		{Name: "Date", Value: acceptedAt.Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: "To", Value: "first@example.test, second@example.test"},
		{Name: "Subject", Value: "Launch"},
		{Name: messageIDHeader, Value: "<original@example.test>"},
	}
	headerPlan, err := prepareHeaders(&headers, "submit.example.test", 2)
	require.NoError(t, err)

	bodyPath := writeTestBodyFile(t, spoolRoot, body)

	tasks, err := buildEgressTasks(egressTaskInput{
		transactionRef: uuid.New().String(),
		tenantID:       tenantID,
		listenerID:     listenerID,
		domain:         "submit.example.test",
		acceptedAt:     acceptedAt,
		copy:           testCopy(t, spoolRoot, headerPlan, bodyPath),
		mailFrom:       "sender@example.test",
		recipients:     []string{"first@example.test", "second@example.test"},
		bodyType:       ravenserver.Body8BitMIME,
		requireTLS:     true,
		deliveryBy:     &ravenserver.DeliveryBy{Seconds: 900, Mode: ravenserver.DeliveryByModeReturn, Trace: true},
		headerPlan:     headerPlan,
		bodyPath:       bodyPath,
		routingDecision: routingDecision{
			TerminalAction:      actionDeliverDedicated,
			UsedListenerDefault: false,
			Outcome:             &mailpolicy.Outcome{RevisionID: ruleID, Revision: 7, Logs: []string{"routed"}},
		},
	}, &smtpDelivery{
		terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER_DEDICATED,
		poolID:             uuid.New().String(),
	})
	require.NoError(t, err)
	require.Len(t, tasks, 2)

	for index, task := range tasks {
		require.NotNil(t, task.GetMetadata())
		require.NotNil(t, task.GetPayload())
		require.NotNil(t, task.GetDeliveryTarget())
		parsedTaskID, parseErr := uuid.Parse(task.GetMetadata().GetTaskId())
		require.NoError(t, parseErr)
		assert.Equal(t, byte(5), parsedTaskID[6]>>4)
		assert.Equal(t, tenantID.String(), task.GetMetadata().GetTenantId())
		assert.Equal(t, listenerID.String(), task.GetMetadata().GetListenerId())
		assert.Equal(t, acceptedAt.Unix(), task.GetMetadata().GetAcceptedAtUtc())
		require.NotNil(t, task.GetMetadata().GetRoutingDecision())
		assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER_DEDICATED, task.GetMetadata().GetRoutingDecision().GetTerminalAction())
		assert.Equal(t, ruleID.String(), task.GetMetadata().GetRoutingDecision().GetScriptRevisionId())
		assert.Equal(t, int32(7), task.GetMetadata().GetRoutingDecision().GetScriptRevision())
		assert.Equal(t, []string{"routed"}, task.GetMetadata().GetRoutingDecision().GetLog())
		assert.False(t, task.GetMetadata().GetRoutingDecision().GetUsedListenerDefault())
		assert.NotNil(t, task.GetDeliveryTarget().GetDirectMx())
		assert.Nil(t, task.GetDeliveryTarget().GetSmarthostRelay())
		assert.Equal(t, events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD, task.GetSigningPolicy())
		assert.Nil(t, task.GetArcSealContext())
		assert.NotEmpty(t, task.GetPayload().GetSpoolKey())
		require.NotNil(t, task.GetPayload().GetEnvelope())
		assert.Equal(t, "sender@example.test", task.GetPayload().GetEnvelope().GetMailFrom())
		require.Len(t, task.GetPayload().GetEnvelope().GetRcptTo(), 1)
		assert.Equal(t, []string{"first@example.test", "second@example.test"}[index], task.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())
		assert.Equal(t, events.BodyType_BODY_TYPE_8BITMIME, task.GetPayload().GetEnvelope().GetBodyType())
		assert.False(t, task.GetPayload().GetEnvelope().GetRequiresSmtputf8())
		assert.True(t, task.GetPayload().GetEnvelope().GetRequireTls())
		require.NotNil(t, task.GetPayload().GetEnvelope().GetDeliveryBy())
		assert.EqualValues(t, 900, task.GetPayload().GetEnvelope().GetDeliveryBy().GetSeconds())
		assert.Equal(t, events.DeliveryByMode_DELIVERY_BY_MODE_RETURN, task.GetPayload().GetEnvelope().GetDeliveryBy().GetMode())
		assert.True(t, task.GetPayload().GetEnvelope().GetDeliveryBy().GetTrace())

		rendered, taskHeaders, renderedBody := renderedMessageParts(t, task)
		assert.Equal(t, headerPlan.submissionMessageID, taskHeaders.Get(submissionMessageIDHdr))
		assert.Equal(t, "<original@example.test>", taskHeaders.Get(originalMessageIDHdr))
		assert.Equal(t, 1, taskHeaders.Count(messageIDHeader))
		assertSubmissionMessageID(t, taskHeaders.Get(messageIDHeader))
		assert.Equal(t, body, renderedBody)
		assert.EqualValues(t, len(rendered)-len(task.GetHeaderBlock()), task.GetPayload().GetSizeBytes(), "the size is the shared copy's")
	}
	assert.NotEqual(t, tasks[0].GetMetadata().GetTaskId(), tasks[1].GetMetadata().GetTaskId())
	_, firstHeaders, _ := renderedMessageParts(t, tasks[0])
	_, secondHeaders, _ := renderedMessageParts(t, tasks[1])
	assert.NotEqual(t, firstHeaders.Get(messageIDHeader), secondHeaders.Get(messageIDHeader))
	assert.Equal(t, tasks[0].GetPayload().GetSpoolKey(), tasks[1].GetPayload().GetSpoolKey(), "both recipients share one copy")
}

func TestBuildSubmissionEgressTasksKeepsDeduplicatedTaskIdentityAcrossRoutingChanges(t *testing.T) {
	spoolRoot := t.TempDir()
	bodyPath := writeTestBodyFile(t, spoolRoot, []byte("body"))
	messageRef := uuid.New().String()
	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: messageIDHeader, Value: "<client@example.test>"},
	}
	headerPlan, err := prepareHeaders(&headers, "submit.example.test", 1)
	require.NoError(t, err)
	input := egressTaskInput{
		tenantID:        uuid.New(),
		listenerID:      uuid.New(),
		domain:          "submit.example.test",
		acceptedAt:      time.Now().UTC(),
		copy:            testCopy(t, spoolRoot, headerPlan, bodyPath),
		mailFrom:        "sender@example.test",
		recipients:      []string{"recipient@example.test"},
		bodyType:        ravenserver.Body7Bit,
		headerPlan:      headerPlan,
		transactionRef:  messageRef,
		bodyPath:        bodyPath,
		routingDecision: routingDecision{TerminalAction: actionDeliver},
		deduplicate:     true,
	}

	first, err := buildEgressTasks(input, &smtpDelivery{terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER})
	require.NoError(t, err)
	input.routingDecision.TerminalAction = actionSmarthostRelay
	second, err := buildEgressTasks(input, &smtpDelivery{
		terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY,
		relayRef:           "relay",
	})
	require.NoError(t, err)

	require.Len(t, first, 1)
	require.Len(t, second, 1)
	assert.Equal(t, first[0].GetMetadata().GetTaskId(), second[0].GetMetadata().GetTaskId())
}

func TestBuildSubmissionEgressTasksSmarthostRelayUsesFilesystemPayload(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	acceptedAt := time.Date(2026, time.April, 26, 16, 0, 0, 0, time.UTC)
	spoolRoot := t.TempDir()
	body := []byte(strings.Repeat("relay-body-", 256))
	headers := mail.Headers{{Name: "Date", Value: acceptedAt.Format(time.RFC1123Z)}, {Name: "From", Value: "sender@example.test"}}
	headerPlan, err := prepareHeaders(&headers, "submit.example.test", 1)
	require.NoError(t, err)

	bodyPath := writeTestBodyFile(t, spoolRoot, body)

	tasks, err := buildEgressTasks(egressTaskInput{
		transactionRef: uuid.New().String(),
		tenantID:       tenantID,
		listenerID:     listenerID,
		domain:         "submit.example.test",
		acceptedAt:     acceptedAt,
		copy:           testCopy(t, spoolRoot, headerPlan, bodyPath),
		mailFrom:       "sender@example.test",
		recipients:     []string{"relay@example.test"},
		bodyType:       ravenserver.BodyBinaryMIME,
		headerPlan:     headerPlan,
		bodyPath:       bodyPath,
		routingDecision: routingDecision{
			TerminalAction:      actionSmarthostRelay,
			UsedListenerDefault: true,
		},
	}, &smtpDelivery{
		terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY,
		relayRef:           "default",
	})
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	assert.NotEmpty(t, tasks[0].GetPayload().GetSpoolKey())
	require.NotNil(t, tasks[0].GetDeliveryTarget().GetSmarthostRelay())
	assert.Equal(t, "default", tasks[0].GetDeliveryTarget().GetSmarthostRelay().GetRelayRef())
	assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY, tasks[0].GetMetadata().GetRoutingDecision().GetTerminalAction())
	assert.True(t, tasks[0].GetMetadata().GetRoutingDecision().GetUsedListenerDefault())
	assert.Empty(t, tasks[0].GetMetadata().GetRoutingDecision().GetScriptRevisionId())
	assert.Equal(t, events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD, tasks[0].GetSigningPolicy())
	assert.Nil(t, tasks[0].GetArcSealContext())
	assert.Equal(t, events.BodyType_BODY_TYPE_BINARYMIME, tasks[0].GetPayload().GetEnvelope().GetBodyType())
	assert.False(t, tasks[0].GetPayload().GetEnvelope().GetRequiresSmtputf8())
	assert.False(t, tasks[0].GetPayload().GetEnvelope().GetRequireTls())
	assert.Nil(t, tasks[0].GetPayload().GetEnvelope().GetDeliveryBy())
	assert.Equal(t, "relay@example.test", tasks[0].GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())
	rendered, taskHeaders, renderedBody := renderedMessageParts(t, tasks[0])
	assert.Equal(t, headerPlan.headerBlock, taskHeaders.ToRaw())
	assert.Equal(t, body, renderedBody)
	assert.Empty(t, tasks[0].GetHeaderBlock(), "a single recipient's Message-ID is in the shared copy")
	assert.EqualValues(t, len(rendered), tasks[0].GetPayload().GetSizeBytes())
}

func TestBuildSubmissionEgressTasksDeliverUsesDirectMxTarget(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	acceptedAt := time.Date(2026, time.April, 26, 17, 0, 0, 0, time.UTC)
	spoolRoot := t.TempDir()
	body := []byte("hello from Corbie")
	headers := mail.Headers{{Name: "Date", Value: acceptedAt.Format(time.RFC1123Z)}, {Name: "From", Value: "sender@example.test"}}
	headerPlan, err := prepareHeaders(&headers, "submit.example.test", 1)
	require.NoError(t, err)

	bodyPath := writeTestBodyFile(t, spoolRoot, body)

	tasks, err := buildEgressTasks(egressTaskInput{
		transactionRef: uuid.New().String(),
		tenantID:       tenantID,
		listenerID:     listenerID,
		domain:         "submit.example.test",
		acceptedAt:     acceptedAt,
		copy:           testCopy(t, spoolRoot, headerPlan, bodyPath),
		mailFrom:       "sender@example.test",
		recipients:     []string{"shared@example.test"},
		bodyType:       ravenserver.Body7Bit,
		headerPlan:     headerPlan,
		bodyPath:       bodyPath,
		routingDecision: routingDecision{
			TerminalAction:      actionDeliver,
			UsedListenerDefault: true,
		},
	}, &smtpDelivery{
		terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER,
	})
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.NotNil(t, tasks[0].GetDeliveryTarget().GetDirectMx())
	assert.Nil(t, tasks[0].GetDeliveryTarget().GetSmarthostRelay())
	assert.Equal(t, events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD, tasks[0].GetSigningPolicy())
	assert.Nil(t, tasks[0].GetArcSealContext())
	assert.NotEmpty(t, tasks[0].GetPayload().GetSpoolKey())
	assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER, tasks[0].GetMetadata().GetRoutingDecision().GetTerminalAction())
	assert.True(t, tasks[0].GetMetadata().GetRoutingDecision().GetUsedListenerDefault())
	_, _, renderedBody := renderedMessageParts(t, tasks[0])
	assert.Equal(t, body, renderedBody)
}

func TestBuildSubmissionEgressTasksDerivesSMTPUTF8FromMessage(t *testing.T) {
	spoolRoot := t.TempDir()
	bodyPath := writeTestBodyFile(t, spoolRoot, []byte("body"))

	tests := []struct {
		name       string
		mailFrom   string
		recipients []string
		subject    string
		want       bool
	}{
		{name: "ascii message", mailFrom: "sender@example.test", recipients: []string{"recipient@example.test"}, subject: "Test email", want: false},
		{name: "non ascii header", mailFrom: "sender@example.test", recipients: []string{"recipient@example.test"}, subject: "Test — email", want: true},
		{name: "non ascii envelope", mailFrom: "möhlmann@example.test", recipients: []string{"recipient@example.test"}, subject: "Test email", want: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			headers := mail.Headers{
				{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
				{Name: "From", Value: "sender@example.test"},
				{Name: "Subject", Value: test.subject},
			}
			headerPlan, err := prepareHeaders(&headers, "submit.example.test", len(test.recipients))
			require.NoError(t, err)

			tasks, err := buildEgressTasks(egressTaskInput{
				transactionRef:  uuid.New().String(),
				tenantID:        uuid.New(),
				listenerID:      uuid.New(),
				domain:          "submit.example.test",
				acceptedAt:      time.Now().UTC(),
				copy:            testCopy(t, spoolRoot, headerPlan, bodyPath),
				mailFrom:        test.mailFrom,
				recipients:      test.recipients,
				bodyType:        ravenserver.Body7Bit,
				headerPlan:      headerPlan,
				bodyPath:        bodyPath,
				routingDecision: routingDecision{TerminalAction: actionDeliver},
			}, &smtpDelivery{terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER})
			require.NoError(t, err)
			require.Len(t, tasks, 1)
			assert.Equal(t, test.want, tasks[0].GetPayload().GetEnvelope().GetRequiresSmtputf8())
		})
	}
}

// testCopy writes the transaction's shared copy of the message to root.
func testCopy(t *testing.T, root string, plan headerPlan, bodyPath string) *scratchCopy {
	t.Helper()
	copied, err := prepareScratchCopy(root, uuid.New(), uuid.New(), plan, bodyPath, time.Now().UTC())
	require.NoError(t, err)
	t.Cleanup(copied.remove)
	return copied
}

// renderedMessageParts returns the message as the task's recipient gets it: the task's own
// headers, then the shared copy.
func renderedMessageParts(t *testing.T, task *events.SmtpEgressTask) ([]byte, mail.Headers, []byte) {
	t.Helper()

	stored, err := os.ReadFile(task.GetPayload().GetSpoolKey())
	require.NoError(t, err)
	rendered := append(append([]byte(nil), task.GetHeaderBlock()...), stored...)

	headerBlock, body, ok := bytes.Cut(rendered, []byte("\r\n\r\n"))
	require.True(t, ok)
	headers := mail.ParseHeaders(headerBlock)
	require.NoError(t, headers.Validate())
	return rendered, headers, append([]byte(nil), body...)
}

// TestBuildSubmissionEgressTasksCarryMessageRefAsCorrelation pins the producer
// invariant behind the notification message_ref field: the transaction
// reference that becomes the reply's message_ref= token is carried on every
// task, so an acceptance event can be joined to the submission that produced it.
func TestBuildSubmissionEgressTasksCarryMessageRefAsCorrelation(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	acceptedAt := time.Date(2026, time.April, 26, 17, 0, 0, 0, time.UTC)
	spoolRoot := t.TempDir()
	transactionRef := uuid.New().String()
	headers := mail.Headers{{Name: "Date", Value: acceptedAt.Format(time.RFC1123Z)}, {Name: "From", Value: "sender@example.test"}}
	headerPlan, err := prepareHeaders(&headers, "submit.example.test", 2)
	require.NoError(t, err)
	bodyPath := writeTestBodyFile(t, spoolRoot, []byte("hello\r\n"))

	tasks, err := buildEgressTasks(egressTaskInput{
		transactionRef: transactionRef,
		tenantID:       tenantID,
		listenerID:     listenerID,
		domain:         "submit.example.test",
		acceptedAt:     acceptedAt,
		copy:           testCopy(t, spoolRoot, headerPlan, bodyPath),
		mailFrom:       "sender@example.test",
		recipients:     []string{"first@example.test", "second@example.test"},
		bodyType:       ravenserver.Body7Bit,
		headerPlan:     headerPlan,
		bodyPath:       bodyPath,
		routingDecision: routingDecision{
			TerminalAction:      actionDeliver,
			UsedListenerDefault: true,
		},
	}, &smtpDelivery{terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER})
	require.NoError(t, err)
	require.Len(t, tasks, 2)
	for _, task := range tasks {
		assert.Equal(t, transactionRef, task.GetMetadata().GetMessageRef())
	}
}
