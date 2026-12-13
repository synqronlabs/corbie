// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	ravenserver "github.com/synqronlabs/raven/server"

	messaging "corbie.sh/bus"
	mailnotify "corbie.sh/notify"
	"corbie.sh/routing/runtime/routingtest"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

func TestFaultReporterSamplesOneEventPerRevisionPerInterval(t *testing.T) {
	reporter := newFaultReporter()
	revision, other := uuid.New(), uuid.New()
	start := time.Unix(1700000000, 0)

	admitted, suppressed := reporter.admit(revision, start)
	assert.True(t, admitted)
	assert.Zero(t, suppressed)
	for i := range 3 {
		admitted, _ = reporter.admit(revision, start.Add(time.Duration(i+1)*time.Second))
		assert.False(t, admitted, "faults inside the interval are suppressed")
	}
	admitted, _ = reporter.admit(other, start.Add(time.Second))
	assert.True(t, admitted, "revisions are sampled independently")

	admitted, suppressed = reporter.admit(revision, start.Add(faultEventInterval))
	assert.True(t, admitted)
	assert.Equal(t, uint64(3), suppressed, "the next event reports how many faults it stands for")
}

type faultEventRecorder struct {
	events chan faultEvent
}

type faultEvent struct {
	subject string
	body    []byte
}

func (r *faultEventRecorder) PublishBytes(_ context.Context, subject string, body []byte, _ ...messaging.PublishOption) error {
	r.events <- faultEvent{subject: subject, body: append([]byte(nil), body...)}
	return nil
}

// A faulting MTA script defers the message, so no accepted event exists; the
// fault event is how the tenant sees the fault, its line, and its log lines.
func TestSessionDataPublishesFaultEventWhenScriptFaultDefers(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID: listenerID, ListenerType: "mta", StreamType: "transactional",
	}, nil).Once()
	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", "function handle(mail, corbie)\n  corbie.log('checking')\n  error('bug')\nend", nil)
	recorder := &faultEventRecorder{events: make(chan faultEvent, 4)}
	publisher, err := mailnotify.NewPublisher(recorder, func(context.Context, string, string) (bool, error) { return true, nil })
	require.NoError(t, err)
	sess.notifications = mailnotify.ProducerOptions{Publisher: publisher}
	sess.faultReports = newFaultReporter()

	err = sess.Data([]byte("From: sender@example.net\r\nSubject: fault\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)

	var event faultEvent
	select {
	case event = <-recorder.events:
	case <-time.After(5 * time.Second):
		t.Fatal("a deferred script fault must publish a fault event")
	}
	assert.Equal(t, mailnotify.EventSubject(tenantID.String(), listenerID.String(), mailnotify.KindFault), event.subject)
	var payload mailnotify.FaultPayload
	require.NoError(t, json.Unmarshal(event.body, &payload))
	assert.Equal(t, "runtime_error", payload.Fault.Reason)
	assert.Equal(t, int32(3), payload.Fault.Line)
	assert.Equal(t, "user@example.test", payload.Recipient)
	assert.True(t, strings.HasPrefix(payload.SMTPResponse, "451 4.3.0"), payload.SMTPResponse)
	assert.Contains(t, payload.Log, "checking")
}
