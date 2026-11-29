package accept_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"corbie.sh/accept"
	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	"corbie.sh/egresspool"
	"corbie.sh/store/objectkey"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/spool"
)

// recorder keeps the order in which the fakes are called.
type recorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *recorder) add(call string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

type fakeSpool struct {
	rec  *recorder
	err  error
	keys []string
}

func (f *fakeSpool) PutFile(_ context.Context, key, path string) (spool.Object, error) {
	f.rec.add("put " + path)
	if f.err != nil {
		return spool.Object{}, f.err
	}
	f.keys = append(f.keys, key)
	return spool.Object{Key: key, Size: 42, SHA256: []byte{1, 2, 3}}, nil
}

type published struct {
	subject string
	msg     proto.Message
}

type fakePublisher struct {
	rec  *recorder
	mu   sync.Mutex
	msgs []published
	fail map[string]error
}

func (f *fakePublisher) Publish(_ context.Context, subject string, msg proto.Message, _ ...bus.PublishOption) error {
	if err := f.fail[subject]; err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(f.msgs, published{subject: subject, msg: msg})
	f.rec.add("publish " + subject)
	return nil
}

func (f *fakePublisher) bySubject(prefix string) []published {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []published
	for _, p := range f.msgs {
		if len(p.subject) >= len(prefix) && p.subject[:len(prefix)] == prefix {
			out = append(out, p)
		}
	}
	return out
}

type fakePools struct {
	leased []db.ListLeasedIPPoolsForStreamTypeRow
	shared []db.IpPool
}

func (f *fakePools) ListLeasedIPPoolsForStreamType(context.Context, db.ListLeasedIPPoolsForStreamTypeParams) ([]db.ListLeasedIPPoolsForStreamTypeRow, error) {
	return f.leased, nil
}

func (f *fakePools) ListIPPoolsByStreamType(context.Context, string) ([]db.IpPool, error) {
	return f.shared, nil
}

type fakeSigner struct {
	rec *recorder
	err error
}

func (f *fakeSigner) Sign(_ context.Context, _ accept.Message, task *accept.Task) error {
	f.rec.add("sign")
	if f.err != nil {
		return f.err
	}
	if smtp, ok := task.Message.(*corbiev1.SmtpEgressTask); ok {
		smtp.HeaderBlock = []byte("DKIM-Signature: test\r\n")
		smtp.Payload.Envelope.MailFrom = "bounce@signed.example"
	}
	return nil
}

type fixture struct {
	rec     *recorder
	spool   *fakeSpool
	pub     *fakePublisher
	pools   *fakePools
	signer  *fakeSigner
	pool    db.IpPool
	tenant  uuid.UUID
	message accept.Message
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	rec := &recorder{}
	pool := db.IpPool{ID: uuid.New(), Name: "shared", StreamType: "transactional", Status: "active", Weight: 100}
	tenant := uuid.New()
	return &fixture{
		rec:    rec,
		spool:  &fakeSpool{rec: rec},
		pub:    &fakePublisher{rec: rec, fail: map[string]error{}},
		pools:  &fakePools{shared: []db.IpPool{pool}},
		signer: &fakeSigner{rec: rec},
		pool:   pool,
		tenant: tenant,
		message: accept.Message{
			TenantID: tenant, MessageID: uuid.New(), AcceptedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC),
			Path: "/scratch/message.eml",
		},
	}
}

func (f *fixture) acceptor(t *testing.T) *accept.Acceptor {
	t.Helper()
	a, err := accept.New("mta", f.spool, f.pub, f.pools, f.signer)
	require.NoError(t, err)
	return a
}

func (f *fixture) metadata() *corbiev1.EgressMetadata {
	return &corbiev1.EgressMetadata{
		TaskId: uuid.NewString(), TenantId: f.tenant.String(), ListenerId: uuid.NewString(),
		AcceptedAtUtc: f.message.AcceptedAt.Unix(), MessageRef: "ref-1",
	}
}

func (f *fixture) outboundTask(recipient string) *accept.Task {
	return &accept.Task{
		Message: &corbiev1.SmtpEgressTask{Metadata: f.metadata(), Payload: &corbiev1.Payload{
			Envelope: &corbiev1.Envelope{MailFrom: "a@example.test", RcptTo: []*corbiev1.Recipient{{Address: recipient}}},
		}},
		Channel:  corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		Outbound: &accept.Outbound{StreamType: "transactional", Recipient: recipient},
		DedupeID: "smtp-" + recipient,
	}
}

func (f *fixture) storeTask() *accept.Task {
	return &accept.Task{
		Message:  &corbiev1.S3EgressTask{Metadata: f.metadata(), Payload: &corbiev1.Payload{}},
		Channel:  corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_S3,
		Subject:  bus.S3EgressSubject,
		DedupeID: "s3",
	}
}

func TestAcceptSignsStoresOnceThenPublishesEveryTask(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	outbound, store := f.outboundTask("first@example.net"), f.storeTask()

	object, err := f.acceptor(t).Accept(t.Context(), f.message, []*accept.Task{outbound, store})
	require.NoError(t, err)

	key := objectkey.SpoolKey(f.tenant, f.message.AcceptedAt, f.message.MessageID)
	assert.Equal(t, []string{key}, f.spool.keys, "the message is stored once, under its spool key")
	assert.Equal(t, key, object.Key)
	assert.Equal(t, []string{"sign", "sign", "put /scratch/message.eml"}, f.rec.calls[:3], "every task is signed before the message is stored")

	for _, task := range []*accept.Task{outbound, store} {
		payload := task.Message.GetPayload()
		assert.Equal(t, key, payload.GetSpoolKey())
		assert.Equal(t, int64(42), payload.GetSizeBytes())
		assert.Equal(t, []byte{1, 2, 3}, payload.GetSha256())
	}
	egress := f.pub.bySubject(bus.SMTPEgressSubjectPrefix)
	require.Len(t, egress, 1)
	assert.Equal(t, bus.SMTPEgressSubjectPrefix+f.pool.ID.String(), egress[0].subject)
	assert.Equal(t, []byte("DKIM-Signature: test\r\n"), egress[0].msg.(*corbiev1.SmtpEgressTask).GetHeaderBlock())
	assert.Len(t, f.pub.bySubject(bus.S3EgressSubject), 1)
	assert.Len(t, f.pub.bySubject("mail.events."), 2, "each task is followed by its task-created ledger fact")
}

func TestAcceptRefusesALeasingWorkspaceWhosePoolsCannotSend(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.pools.leased = []db.ListLeasedIPPoolsForStreamTypeRow{{ID: uuid.New(), Status: "paused", Weight: 100}}

	_, err := f.acceptor(t).Accept(t.Context(), f.message, []*accept.Task{f.storeTask(), f.outboundTask("r@example.net")})
	require.ErrorIs(t, err, egresspool.ErrLeasedPoolsUnavailable)
	assert.Empty(t, f.rec.calls, "nothing is signed, stored, or published")
}

func TestAcceptPublishesNothingWhenTheSpoolIsFull(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.spool.err = spool.ErrFull

	_, err := f.acceptor(t).Accept(t.Context(), f.message, []*accept.Task{f.outboundTask("r@example.net")})
	require.ErrorIs(t, err, spool.ErrFull)
	assert.Empty(t, f.pub.msgs)
}

func TestAcceptStopsWhenSigningFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.signer.err = errors.New("no key")

	_, err := f.acceptor(t).Accept(t.Context(), f.message, []*accept.Task{f.outboundTask("r@example.net")})
	require.ErrorContains(t, err, "no key")
	assert.Empty(t, f.spool.keys)
	assert.Empty(t, f.pub.msgs)
}

func TestAcceptReportsAFullStream(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.pub.fail[bus.S3EgressSubject] = errors.New("nats: API error: code=503 err_code=10077 description=maximum bytes exceeded")

	_, err := f.acceptor(t).Accept(t.Context(), f.message, []*accept.Task{f.storeTask()})
	require.ErrorIs(t, err, accept.ErrStreamFull)
}

func TestAcceptReportsAnyOtherPublishFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.pub.fail[bus.S3EgressSubject] = errors.New("nats: timeout")

	_, err := f.acceptor(t).Accept(t.Context(), f.message, []*accept.Task{f.storeTask()})
	require.ErrorContains(t, err, "nats: timeout")
	assert.NotErrorIs(t, err, accept.ErrStreamFull)
}

func TestAcceptTreatsADedupeConflictAsQueued(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.pub.fail[bus.S3EgressSubject] = &jetstream.APIError{ErrorCode: 10158, Description: "duplicate message id is in process"}

	_, err := f.acceptor(t).Accept(t.Context(), f.message, []*accept.Task{f.storeTask()})
	require.NoError(t, err)
	assert.Len(t, f.pub.bySubject("mail.events."), 1, "the task-created fact still follows")
}

func TestAcceptRejectsMalformedInput(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	foreign := f.storeTask()
	foreign.Message.GetMetadata().TenantId = uuid.NewString()
	both := f.outboundTask("r@example.net")
	both.Subject = bus.S3EgressSubject
	neither := f.storeTask()
	neither.Subject = ""
	noDedupe := f.storeTask()
	noDedupe.DedupeID = ""
	noMessage := f.message
	noMessage.Path = ""

	for name, tc := range map[string]struct {
		msg  accept.Message
		task *accept.Task
	}{
		"another tenant's task": {f.message, foreign},
		"both targets":          {f.message, both},
		"no target":             {f.message, neither},
		"no dedupe ID":          {f.message, noDedupe},
		"no scratch file":       {noMessage, f.storeTask()},
		"no task message":       {f.message, &accept.Task{Subject: "x", DedupeID: "x"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.acceptor(t).Accept(t.Context(), tc.msg, []*accept.Task{tc.task})
			require.Error(t, err)
		})
	}
	assert.Empty(t, f.rec.calls)
}

func TestNewRequiresItsDependencies(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, err := accept.New("", f.spool, f.pub, f.pools, f.signer)
	require.Error(t, err)
	_, err = accept.New("mta", f.spool, f.pub, f.pools, nil)
	require.Error(t, err)
}

func TestAcceptRecordsTheTaskAsBuiltNotAsSigned(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	outbound := f.outboundTask("first@example.net")

	_, err := f.acceptor(t).Accept(t.Context(), f.message, []*accept.Task{outbound})
	require.NoError(t, err)

	egress := f.pub.bySubject(bus.SMTPEgressSubjectPrefix)
	require.Len(t, egress, 1)
	assert.Equal(t, "bounce@signed.example", egress[0].msg.(*corbiev1.SmtpEgressTask).GetPayload().GetEnvelope().GetMailFrom())
	events := f.pub.bySubject(bus.MailLedgerSubject)
	require.Len(t, events, 1)
	event, ok := events[0].msg.(*corbiev1.MailEvent)
	require.True(t, ok)
	assert.Equal(t, "example.test", event.GetSenderDomain(), "the ledger keeps the sender the service built the task with")
	assert.Equal(t, int64(42), int64(event.GetSizeBytes()))
}

func duplicateConflict() error {
	return &jetstream.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"}
}

// A dedupe conflict is a peer storing the identical task or fact, so the message is accepted.
func TestAcceptTreatsDuplicateConflictsAsQueued(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{bus.S3EgressSubject, bus.MailLedgerSubject} {
		f := newFixture(t)
		f.pub.fail[subject] = duplicateConflict()

		_, err := f.acceptor(t).Accept(t.Context(), f.message, []*accept.Task{f.storeTask()})

		require.NoError(t, err, subject)
	}
}

func TestPrepareStoresAndRoutesWithoutPublishing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	outbound := f.outboundTask("first@example.net")
	acceptor := f.acceptor(t)

	prepared, err := acceptor.Prepare(t.Context(), f.message, []*accept.Task{outbound})
	require.NoError(t, err)

	assert.Len(t, f.spool.keys, 1)
	assert.Empty(t, f.pub.bySubject(""), "nothing is published before Publish")
	assert.Equal(t, bus.SMTPEgressSubjectPrefix+f.pool.ID.String(), prepared.Subject(0))
	assert.Equal(t, prepared.Object.Key, outbound.Message.GetPayload().GetSpoolKey())
	assert.NotEmpty(t, outbound.Message.(*corbiev1.SmtpEgressTask).GetHeaderBlock(), "the task is signed")

	require.NoError(t, acceptor.Publish(t.Context(), prepared))
	assert.Len(t, f.pub.bySubject(bus.SMTPEgressSubjectPrefix), 1)
}
