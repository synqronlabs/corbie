// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"errors"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"

	mailpolicy "corbie.sh/routing/policy"
	"corbie.sh/routing/runtime/routingtest"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

func scriptSession(router scriptRouter) *session {
	return &session{
		listener:  db.Listener{ID: uuid.New(), ListenerType: listenerType, StreamType: "transactional"},
		tenantID:  uuid.New(),
		from:      "sender@example.test",
		to:        []string{"recipient@example.test", "vip@example.test"},
		rules:     &dbmocks.MockQuerier{},
		evaluator: router,
	}
}

func TestResolveRoutingDecisionWithoutScriptDelivers(t *testing.T) {
	decision, err := scriptSession(routingtest.Default{}).resolveRoutingDecision(context.Background(), routingMessage{headers: mail.Headers{{Name: "Subject", Value: "Hi"}}, ref: "ref", headerBytes: 10})
	require.NoError(t, err)
	assert.Equal(t, actionDeliver, decision.TerminalAction)
	assert.True(t, decision.UsedListenerDefault)
	assert.JSONEq(t, `{}`, string(decision.TerminalActionPayload), "the default prefers the workspace's leased pools")
}

func TestResolveRoutingDecisionExplicitSharedDeliveryAsksForSharedPools(t *testing.T) {
	router := routingtest.Script(t, listenerType, `function handle(mail, corbie)
  return corbie.deliver:shared()
end`, nil)
	decision, err := scriptSession(router).resolveRoutingDecision(context.Background(), routingMessage{headers: mail.Headers{{Name: "Subject", Value: "Hi"}}, ref: "ref", headerBytes: 10})
	require.NoError(t, err)
	assert.Equal(t, actionDeliver, decision.TerminalAction)
	assert.False(t, decision.UsedListenerDefault)
	assert.JSONEq(t, `{"shared_pools":true}`, string(decision.TerminalActionPayload))
}

func TestResolveRoutingDecisionRunsOncePerTransaction(t *testing.T) {
	poolID := uuid.New()
	router := routingtest.Script(t, listenerType, `local deps = { pool = { "vip-outbound" } }
function handle(mail, corbie)
  corbie.header:set("X-Campaign", "launch")
  corbie.recipients:add("audit@example.test")
  for _, rcpt in ipairs(mail.envelope.rcpt_to) do
    if rcpt == "vip@example.test" and mail.headers:get("subject") == "Launch" then
      return corbie.deliver:dedicated{ pool = "vip-outbound" }
    end
  end
end`, map[string]string{"vip-outbound": poolID.String()})

	decision, err := scriptSession(router).resolveRoutingDecision(context.Background(), routingMessage{headers: mail.Headers{{Name: "Subject", Value: "Launch"}}, ref: "ref", headerBytes: 10})
	require.NoError(t, err)
	assert.Equal(t, actionDeliverDedicated, decision.TerminalAction)
	assert.JSONEq(t, `{"pool_id":"`+poolID.String()+`"}`, string(decision.TerminalActionPayload))
	assert.Equal(t, []modifyHeaderOperation{{Op: "set", Header: "X-Campaign", Value: "launch"}}, decision.HeaderOperations)
	assert.Equal(t, []string{"audit@example.test"}, decision.AdditionalRecipients)
	assert.Equal(t, int32(1), decision.scriptRevision())
}

// Unsafe header edits are script faults: the submission default applies and
// no edit reaches the message, instead of the legacy 550 rejection.
func TestUnsafeHeaderEditsFaultToDefaultDelivery(t *testing.T) {
	for name, source := range map[string]string{
		"crlf injection":   `function handle(mail, corbie) corbie.header:set("Subject", "Launch\r\nBcc: blind@example.test") end`,
		"singleton append": `function handle(mail, corbie) corbie.header:append("Da" .. "te", "Fri, 24 Apr 2026 13:00:00 +0000") end`,
		"protected header": `function handle(mail, corbie) corbie.header:append("X-Trace\r\nReturn-Path", "<spoof@example.test>") end`,
	} {
		t.Run(name, func(t *testing.T) {
			decision, err := scriptSession(routingtest.Script(t, listenerType, source, nil)).resolveRoutingDecision(context.Background(), routingMessage{headers: mail.Headers{{Name: "Subject", Value: "Launch"}}, ref: "ref", headerBytes: 10})
			require.NoError(t, err)
			assert.Equal(t, actionDeliver, decision.TerminalAction)
			assert.Empty(t, decision.HeaderOperations)
			require.NotNil(t, decision.Outcome.Fault)
			assert.Equal(t, mailpolicy.FaultReasonInvalidEffect, decision.Outcome.Fault.Reason)
		})
	}
}

func TestDeferAndRejectTerminals(t *testing.T) {
	decision, err := scriptSession(routingtest.Script(t, listenerType, `function handle(mail, corbie)
  return corbie.defer{ text = "risk service unavailable" }
end`, nil)).resolveRoutingDecision(context.Background(), routingMessage{headers: nil, ref: "ref", headerBytes: 10})
	require.NoError(t, err)
	result, err := resolveTerminalAction(decision)
	require.NoError(t, err)
	assert.Equal(t, "deferred", result.disposition)
	require.NotNil(t, result.smtpError)
	assert.Equal(t, 451, result.smtpError.Code)
	assert.Equal(t, ravenserver.EnhancedCode{4, 3, 0}, result.smtpError.EnhancedCode)
	assert.Equal(t, "risk service unavailable", result.smtpError.Message)

	decision, err = scriptSession(routingtest.Script(t, listenerType, `function handle(mail, corbie)
  return corbie.reject{ text = "sending from " .. mail.sender.domain .. " is not permitted", reason = "blocked" }
end`, nil)).resolveRoutingDecision(context.Background(), routingMessage{headers: nil, ref: "ref", headerBytes: 10})
	require.NoError(t, err)
	result, err = resolveTerminalAction(decision)
	require.NoError(t, err)
	assert.Equal(t, "rejected", result.disposition)
	assert.Equal(t, "sending from example.test is not permitted", result.smtpError.Message)
	assert.Equal(t, "blocked", result.auditReason)
}

func TestRoutingInfrastructureFaultIsAnError(t *testing.T) {
	router := routingtest.Script(t, listenerType, `function handle(mail, corbie) end`, nil)
	router.Err = errors.New("database unavailable")
	_, err := scriptSession(router).resolveRoutingDecision(context.Background(), routingMessage{headers: nil, ref: "ref", headerBytes: 10})
	require.Error(t, err)

	_, err = scriptSession(nil).resolveRoutingDecision(context.Background(), routingMessage{headers: nil, ref: "ref", headerBytes: 10})
	require.ErrorIs(t, err, errScriptRouterUnavailable)
}

func TestScriptSeesTheClientEHLOName(t *testing.T) {
	conn, cleanup := newAuthenticatedSubmissionTestConn(t)
	defer cleanup()
	conn.Hostname = " client.example.test "
	session := scriptSession(routingtest.Script(t, listenerType, `function handle(mail, corbie)
  return corbie.reject{ text = "ehlo=" .. mail.session.ehlo_name }
end`, nil))
	session.conn = conn

	decision, err := session.resolveRoutingDecision(context.Background(), routingMessage{ref: "ref", headerBytes: 10})
	require.NoError(t, err)
	result, err := resolveTerminalAction(decision)
	require.NoError(t, err)
	require.NotNil(t, result.smtpError)
	assert.Equal(t, "ehlo=client.example.test", result.smtpError.Message)
}
