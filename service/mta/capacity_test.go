package mta

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"corbie.sh/routing/runtime/routingtest"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

func TestCapacityAnswers421WhenSessionsRunOut(t *testing.T) {
	c := newCapacity(2, 1<<20)

	require.NoError(t, c.admit())
	require.NoError(t, c.admit())
	assert.Equal(t, errPodBusy, c.admit())
	assert.Equal(t, 421, errPodBusy.Code)

	c.leave()
	assert.NoError(t, c.admit(), "a session that leaves frees its slot")
}

func TestCapacityAnswers421WhenScratchRunsOut(t *testing.T) {
	c := newCapacity(10, 100)

	c.useScratch(100)
	assert.Equal(t, errPodBusy, c.admit())

	c.freeScratch(1)
	assert.NoError(t, c.admit())
}

func TestNilCapacityAdmitsEverything(t *testing.T) {
	var c *capacity
	require.NoError(t, c.admit())
	c.useScratch(1 << 40)
	c.leave()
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
function handle(mail, mx)
  return mx.relay:smtp{ ref = "relay-primary" }
end`, nil)
	sess.publisher = &recordingPublisher{}
	sess.capacity = newCapacity(10, 1<<30)

	require.NoError(t, sess.Data([]byte("From: sender@example.net\r\nSubject: scratch\r\n"), strings.NewReader("hello")))

	assert.Zero(t, sess.capacity.scratchBytes.Load())
}
