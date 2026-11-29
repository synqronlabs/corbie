package mta

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/routing/runtime/routingtest"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

type staticHolds struct {
	holds db.GetTenantHoldsRow
}

func (h staticHolds) GetTenantHolds(context.Context, uuid.UUID) (db.GetTenantHoldsRow, error) {
	return h.holds, nil
}

// recordingPublisher keeps every message it is asked to publish.
type recordingPublisher struct {
	mu   sync.Mutex
	msgs map[string][]proto.Message
}

func (p *recordingPublisher) Publish(_ context.Context, subject string, msg proto.Message, _ ...messaging.PublishOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.msgs == nil {
		p.msgs = make(map[string][]proto.Message)
	}
	p.msgs[subject] = append(p.msgs[subject], msg)
	return nil
}

// An outbound hold accepts the inbound message and sends nothing: the relay is recorded as created
// and suppressed by the hold, and with no other task the message is not stored.
func TestSessionDataWithholdsOutboundTasksOfAnOutboundHeldWorkspace(t *testing.T) {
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
	sess.tenantState = staticHolds{holds: db.GetTenantHoldsRow{Outbound: true}}
	publisher := &recordingPublisher{}
	sess.publisher = publisher

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: held\r\n"), strings.NewReader("hello"))

	require.NoError(t, err)
	assert.Equal(t, 1, sess.acceptedMessages)
	assert.Empty(t, publisher.msgs[messaging.SMTPEgressSmarthostSubject], "a held workspace queues nothing")
	assert.Zero(t, storedMessageCount(t, sess))
	var types []events.MailEventType
	for _, msg := range publisher.msgs[messaging.MailLedgerSubject] {
		event, ok := msg.(*events.MailEvent)
		require.True(t, ok)
		types = append(types, event.GetEventType())
		if event.GetEventType() == events.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED {
			assert.Equal(t, "outbound_hold", event.GetSuppressionReason())
			assert.Equal(t, "tenant", event.GetSuppressionScope())
		}
	}
	assert.ElementsMatch(t, []events.MailEventType{
		events.MailEventType_MAIL_EVENT_TYPE_EGRESS_TASK_CREATED,
		events.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED,
	}, types)
}
