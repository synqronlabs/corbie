// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"strings"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	ravenserver "github.com/synqronlabs/raven/server"

	"corbie.sh/accept"
	"corbie.sh/routing/runtime/routingtest"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

func TestBusyPodAnswers421(t *testing.T) {
	c := accept.NewCapacity(1, 1<<20)

	require.NoError(t, admitSession(c))
	assert.Equal(t, errPodBusy, admitSession(c))
	assert.Equal(t, 421, errPodBusy.Code)
	assert.Equal(t, ravenserver.EnhancedCode{4, 3, 2}, errPodBusy.EnhancedCode)
}

// DATA counts what it writes to scratch while the transaction runs, and gives it all back.
func TestSessionDataReturnsItsScratchBytes(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID, tenantID := uuid.New(), uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID: listenerID, ListenerType: "mta", StreamType: "transactional",
	}, nil).Once()
	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { relay = { "relay-primary" } }
function handle(mail, corbie)
  return corbie.relay:smtp{ ref = "relay-primary" }
end`, nil)
	sess.publisher = &recordingPublisher{}
	sess.capacity = accept.NewCapacity(10, 1<<30)

	require.NoError(t, sess.Data([]byte("From: sender@example.net\r\nSubject: scratch\r\n"), strings.NewReader("hello")))

	assert.Zero(t, sess.capacity.ScratchBytes())
}
