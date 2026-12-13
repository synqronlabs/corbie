// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package accept_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"uuid"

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
	shared []db.ListIPPoolsByStreamTypeRow
}

func (f *fakePools) ListLeasedIPPoolsForStreamType(context.Context, db.ListLeasedIPPoolsForStreamTypeParams) ([]db.ListLeasedIPPoolsForStreamTypeRow, error) {
	return f.leased, nil
}

func (f *fakePools) ListIPPoolsByStreamType(context.Context, string) ([]db.ListIPPoolsByStreamTypeRow, error) {
	return f.shared, nil
}

type noSuppression struct{}

func (noSuppression) SuppressedRecipients(context.Context, uuid.UUID, []string) (map[string]accept.Suppression, error) {
	return nil, nil
}

type fixedSuppression map[string]accept.Suppression

func (f fixedSuppression) SuppressedRecipients(context.Context, uuid.UUID, []string) (map[string]accept.Suppression, error) {
	return f, nil
}

type failingSuppression struct{ err error }

func (f failingSuppression) SuppressedRecipients(context.Context, uuid.UUID, []string) (map[string]accept.Suppression, error) {
	return nil, f.err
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
		pools:  &fakePools{shared: []db.ListIPPoolsByStreamTypeRow{{IpPool: pool, EffectiveWeight: 100}}},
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
	a, err := accept.New("mta", f.spool, f.pub, f.pools, f.signer, noSuppression{})
	require.NoError(t, err)
	return a
}

func (f *fixture) metadata() *corbiev1.EgressMetadata {
	return &corbiev1.EgressMetadata{
		TaskId: uuid.New().String(), TenantId: f.tenant.String(), ListenerId: uuid.New().String(),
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

	result, err := f.acceptor(t).Accept(t.Context(), f.message, []*accept.Task{outbound, store})
	require.NoError(t, err)

	key := objectkey.SpoolKey(f.tenant, f.message.AcceptedAt, f.message.MessageID)
	assert.Equal(t, []string{key}, f.spool.keys, "the message is stored once, under its spool key")
	assert.Equal(t, key, result.Object.Key)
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

func TestAcceptSuppressesARecipientBeforePublishingItsTask(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	outbound, store := f.outboundTask("r@example.net"), f.storeTask()
	reader := fixedSuppression{
		"r@example.net": {
			Cause:         corbiev1.SuppressionCause_SUPPRESSION_CAUSE_TENANT_LIST,
			Scope:         "tenant",
			Reason:        "bounce",
			FeedbackCount: 3,
		},
	}
	acceptor, err := accept.New("mta", f.spool, f.pub, f.pools, f.signer, reader)
	require.NoError(t, err)

	result, err := acceptor.Accept(t.Context(), f.message, []*accept.Task{outbound, store})
	require.NoError(t, err)
	require.Len(t, result.Suppressed, 1)
	assert.Equal(t, "r@example.net", result.Suppressed[0].Recipient)
	assert.Equal(t, outbound.Message.GetMetadata().GetTaskId(), result.Suppressed[0].TaskID)
	assert.Equal(t, []string{objectkey.SpoolKey(f.tenant, f.message.AcceptedAt, f.message.MessageID)}, f.spool.keys)

	assert.Empty(t, f.pub.bySubject(bus.SMTPEgressSubjectPrefix), "the suppressed task is not queued")
	assert.Len(t, f.pub.bySubject(bus.S3EgressSubject), 1, "an unsuppressed task is still queued")

	var created, suppressed *corbiev1.MailEvent
	for _, published := range f.pub.bySubject(bus.MailLedgerSubject) {
		event, ok := published.msg.(*corbiev1.MailEvent)
		require.True(t, ok)
		switch {
		case event.GetTaskId() == result.Suppressed[0].TaskID &&
			event.GetEventType() == corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_TASK_CREATED:
			created = event
		case event.GetTaskId() == result.Suppressed[0].TaskID &&
			event.GetEventType() == corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED:
			suppressed = event
		}
	}
	require.NotNil(t, created, "the suppressed task is recorded as created")
	assert.Zero(t, created.GetUsageUnits(), "a suppressed task carries no usage")
	require.NotNil(t, suppressed, "the suppressed task has a terminal suppressed fact")
	assert.Equal(t, "tenant", suppressed.GetSuppressionScope())
	assert.Equal(t, "bounce", suppressed.GetSuppressionReason())
	assert.Equal(t, uint64(3), suppressed.GetSuppressionFeedbackCount())
}

func TestAcceptDefersWhenSuppressionCannotBeRead(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	acceptor, err := accept.New("mta", f.spool, f.pub, f.pools, f.signer, failingSuppression{err: errors.New("database unavailable")})
	require.NoError(t, err)

	_, err = acceptor.Accept(t.Context(), f.message, []*accept.Task{f.outboundTask("r@example.net")})
	require.ErrorContains(t, err, "suppression lookup")
	assert.Empty(t, f.spool.keys, "nothing is stored before the suppression check succeeds")
	assert.Empty(t, f.pub.msgs, "nothing is published before the suppression check succeeds")
}

func TestAcceptRefusesALeasingWorkspaceWhosePoolsCannotSend(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.pools.leased = []db.ListLeasedIPPoolsForStreamTypeRow{{IpPool: db.IpPool{ID: uuid.New(), Status: "paused", Weight: 100}, EffectiveWeight: 100}}

	_, err := f.acceptor(t).Accept(t.Context(), f.message, []*accept.Task{f.storeTask(), f.outboundTask("r@example.net")})
	require.ErrorIs(t, err, egresspool.ErrLeasedPoolsUnavailable)
	assert.Empty(t, f.rec.calls, "nothing is signed, stored, or published")
}

func TestAcceptSendsSharedPoolTasksPastTheWorkspaceLease(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.pools.leased = []db.ListLeasedIPPoolsForStreamTypeRow{{IpPool: db.IpPool{ID: uuid.New(), Status: "active", Weight: 100}, EffectiveWeight: 100, Eligible: true}}
	task := f.outboundTask("r@example.net")
	task.Outbound.SharedPools = true

	_, err := f.acceptor(t).Accept(t.Context(), f.message, []*accept.Task{task})
	require.NoError(t, err)
	require.NotEmpty(t, f.pub.msgs)
	assert.Equal(t, bus.SMTPEgressSubjectPrefix+f.pool.ID.String(), f.pub.msgs[0].subject)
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
	foreign.Message.GetMetadata().TenantId = uuid.New().String()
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
	_, err := accept.New("", f.spool, f.pub, f.pools, f.signer, noSuppression{})
	require.Error(t, err)
	_, err = accept.New("mta", f.spool, f.pub, f.pools, nil, noSuppression{})
	require.Error(t, err)
	_, err = accept.New("mta", f.spool, f.pub, f.pools, f.signer, nil)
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
