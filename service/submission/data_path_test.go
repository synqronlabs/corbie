// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
	"unsafe"

	"corbie.sh/accept"
	"corbie.sh/routing/runtime/routingtest"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"

	ravenio "github.com/synqronlabs/raven/io"
	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	messaging "corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
	"corbie.sh/telemetry"
)

func TestSessionDataRejectsWhenEgressTaskBuildFails(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	queries := &dbmocks.MockQuerier{}
	grantTestSendingDomain(queries)
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		ID:             testSendingDomainID,
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()

	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()

	tracer := sdktrace.NewTracerProvider().Tracer("smtp-submission-test")
	ctx, span := tracer.Start(context.Background(), "smtp.submission.test-session")
	defer span.End()

	spoolRoot := t.TempDir()
	var logs bytes.Buffer
	logger, err := telemetry.NewLogger(&logs, "smtp-submission-test", "test", "info")
	require.NoError(t, err)
	session := &session{
		logger:     logger,
		tracer:     tracer,
		ctx:        ctx,
		span:       span,
		sessionID:  uuid.New().String(),
		domain:     "submit.example.test",
		conn:       conn,
		scratchDir: spoolRoot,
		rules:      queries,
		evaluator:  routingtest.Default{},
		tenantID:   tenantID,
		listener: db.Listener{
			ID:           listenerID,
			TenantID:     tenantID,
			ListenerType: listenerType,
			StreamType:   "transactional",
		},
		bodyType: ravenserver.BodyType("BROKEN"),
		from:     "sender@example.test",
		to:       []string{"recipient@example.test"},
	}

	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: "To", Value: "recipient@example.test"},
		{Name: "Subject", Value: "Launch"},
		{Name: "Content-Type", Value: "text/plain; charset=utf-8"},
	}
	require.NoError(t, headers.Validate())
	body := "corbie-data-path"

	err = session.Data(ravenserver.MessageHeaders(headers.ToRaw()), strings.NewReader(body))
	require.Error(t, err)

	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{4, 3, 0}, smtpErr.EnhancedCode)
	require.NotEmpty(t, session.transactionRef)
	assert.Equal(t, "unable to prepare egress tasks; support_ref="+session.transactionRef, smtpErr.Message)
	supportRef := strings.TrimPrefix(smtpErr.Message, "unable to prepare egress tasks; support_ref=")
	records := jsonLogRecords(t, logs.Bytes())
	var supportLogs []map[string]any
	for _, record := range records {
		if record["support_ref"] == supportRef {
			supportLogs = append(supportLogs, record)
		}
	}
	require.Len(t, supportLogs, 1)
	assert.Equal(t, "egress_task_build_failed", supportLogs[0]["reason"])
	assert.NotEmpty(t, supportLogs[0]["cause"])
	assert.Equal(t, trace.SpanContextFromContext(ctx).TraceID().String(), supportLogs[0]["trace_id"])
	assert.Equal(t, tenantID.String(), supportLogs[0]["tenant_id"])
	assert.Equal(t, listenerID.String(), supportLogs[0]["listener_id"])
	assert.Empty(t, session.DataSuccessResponse())
	assert.Zero(t, session.acceptedMessages)
	queries.AssertExpectations(t)
}

func jsonLogRecords(t *testing.T, data []byte) []map[string]any {
	t.Helper()

	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	records := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		var record map[string]any
		require.NoError(t, json.Unmarshal(line, &record))
		records = append(records, record)
	}
	return records
}

func TestSessionDataAddRecipientPublishesExpandedEnvelope(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	poolID := uuid.New()
	queries := &dbmocks.MockQuerier{}
	grantTestSendingDomain(queries)
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		ID:             testSendingDomainID,
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetIPPool(mock.Anything, poolID).Return(db.IpPool{ID: poolID, Status: "active"}, nil).Once()
	queries.EXPECT().GetDedicatedIPLease(mock.Anything, db.GetDedicatedIPLeaseParams{TenantID: tenantID, PoolID: poolID}).Return(db.DedicatedIpLease{TenantID: tenantID, PoolID: poolID}, nil).Once()

	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()

	tracer := otel.Tracer("smtp-submission-test")
	ctx, span := tracer.Start(context.Background(), "smtp.submission.test-session")
	defer span.End()

	spoolRoot := t.TempDir()
	publisher := &recordingSubmissionPublisher{}
	egressPublisher, stored := testEgressPublisher(t, publisher, queries)
	metrics, err := newMetrics(otel.Meter("smtp-submission-test"))
	require.NoError(t, err)
	session := &session{
		logger:     slog.New(slog.DiscardHandler),
		tracer:     tracer,
		ctx:        ctx,
		span:       span,
		sessionID:  uuid.New().String(),
		domain:     "submit.example.test",
		conn:       conn,
		scratchDir: spoolRoot,
		rules:      queries,
		evaluator: routingtest.Script(t, listenerType, `local deps = { pool = { "dev-pool" } }
function handle(mail, corbie)
  corbie.recipients:add("audit@example.test")
  return corbie.deliver:dedicated{ pool = "dev-pool" }
end`, map[string]string{"dev-pool": poolID.String()}),
		egressPublisher: egressPublisher,
		metrics:         metrics,
		tenantID:        tenantID,
		listener: db.Listener{
			ID:           listenerID,
			TenantID:     tenantID,
			ListenerType: listenerType,
			StreamType:   "transactional",
		},
		bodyType: ravenserver.Body8BitMIME,
		from:     "sender@example.test",
		to:       []string{"recipient@example.test"},
	}

	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: "To", Value: "recipient@example.test"},
		{Name: "Subject", Value: "Audit copy"},
		{Name: "Content-Type", Value: "text/plain; charset=utf-8"},
	}
	require.NoError(t, headers.Validate())
	body := "corbie-audit-copy"

	err = session.Data(ravenserver.MessageHeaders(headers.ToRaw()), strings.NewReader(body))
	require.NoError(t, err)
	require.Len(t, publisher.subjects, 2)
	require.Len(t, publisher.tasks, 2)
	assert.Equal(t, smtpEgressPoolSubjectPrefix+poolID.String(), publisher.subjects[0])
	assert.Equal(t, smtpEgressPoolSubjectPrefix+poolID.String(), publisher.subjects[1])
	// Tasks publish concurrently, so their order is not fixed.
	assert.ElementsMatch(t, []string{"recipient@example.test", "audit@example.test"}, []string{
		publisher.tasks[0].GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress(),
		publisher.tasks[1].GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress(),
	})
	assert.Equal(t, 1, session.acceptedMessages)
	assert.Len(t, session.to, 2)
	require.Len(t, publisher.acceptanceBatches, 1)
	batch := publisher.acceptanceBatches[0]
	require.Len(t, batch.GetEvents(), 1)
	assert.Equal(t, events.MailEventType_MAIL_EVENT_TYPE_MESSAGE_SUBMISSION_ACCEPTED, batch.GetEvents()[0].GetEventType())
	assert.NotEmpty(t, publisher.tasks[0].GetMetadata().GetMessageRef())
	assert.Equal(t, batch.GetBatchId(), publisher.tasks[0].GetMetadata().GetMessageRef())
	assert.Equal(t, batch.GetBatchId(), publisher.tasks[1].GetMetadata().GetMessageRef())
	assert.Equal(t, "message_ref="+batch.GetBatchId(), session.DataSuccessResponse())

	firstHeaders, firstBody := storedMessageParts(t, stored, publisher.tasks[0])
	secondHeaders, secondBody := storedMessageParts(t, stored, publisher.tasks[1])
	assert.Equal(t, 1, firstHeaders.Count(messageIDHeader))
	assert.Equal(t, 1, secondHeaders.Count(messageIDHeader))
	assert.NotEqual(t, firstHeaders.Get(messageIDHeader), secondHeaders.Get(messageIDHeader))
	assert.Equal(t, firstHeaders.Get(submissionMessageIDHdr), secondHeaders.Get(submissionMessageIDHdr))
	assert.Equal(t, publisher.tasks[0].GetPayload().GetSpoolKey(), publisher.tasks[1].GetPayload().GetSpoolKey(), "both recipients share one stored copy")
	assert.Equal(t, 1, stored.Len())
	assert.Equal(t, []byte(body), firstBody)
	assert.Equal(t, []byte(body), secondBody)
	// The client declared BODY=8BITMIME, but the accepted body is ASCII, so the
	// egress task must not require 8BITMIME downstream.
	assert.Equal(t, events.BodyType_BODY_TYPE_7BIT, publisher.tasks[0].GetPayload().GetEnvelope().GetBodyType())
	session.Reset()
	assert.Empty(t, session.DataSuccessResponse())
	queries.AssertExpectations(t)
}

func TestSessionDataStoresTheCopyAndClearsScratch(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	poolID := uuid.New()
	queries := &dbmocks.MockQuerier{}
	grantTestSendingDomain(queries)
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		ID:             testSendingDomainID,
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetIPPool(mock.Anything, poolID).Return(db.IpPool{ID: poolID, Status: "active"}, nil).Once()
	queries.EXPECT().GetDedicatedIPLease(mock.Anything, db.GetDedicatedIPLeaseParams{TenantID: tenantID, PoolID: poolID}).Return(db.DedicatedIpLease{TenantID: tenantID, PoolID: poolID}, nil).Once()

	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()

	tracer := otel.Tracer("smtp-submission-test")
	ctx, span := tracer.Start(context.Background(), "smtp.submission.test-session")
	defer span.End()

	scratchDir := t.TempDir()
	publisher := &recordingSubmissionPublisher{}
	egressPublisher, stored := testEgressPublisher(t, publisher, queries)
	metrics, err := newMetrics(otel.Meter("smtp-submission-test"))
	require.NoError(t, err)
	session := &session{
		logger:     slog.New(slog.DiscardHandler),
		tracer:     tracer,
		ctx:        ctx,
		span:       span,
		sessionID:  uuid.New().String(),
		domain:     "submit.example.test",
		conn:       conn,
		scratchDir: scratchDir,
		capacity:   accept.NewCapacity(10, 1<<30),
		rules:      queries,
		evaluator: routingtest.Script(t, listenerType, `local deps = { pool = { "dev-pool" } }
function handle(mail, corbie)
  return corbie.deliver:dedicated{ pool = "dev-pool" }
end`, map[string]string{"dev-pool": poolID.String()}),
		egressPublisher: egressPublisher,
		metrics:         metrics,
		tenantID:        tenantID,
		listener: db.Listener{
			ID:           listenerID,
			TenantID:     tenantID,
			ListenerType: listenerType,
			StreamType:   "transactional",
		},
		bodyType: ravenserver.Body8BitMIME,
		from:     "sender@example.test",
		to:       []string{"recipient@example.test"},
	}

	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: "To", Value: "recipient@example.test"},
		{Name: "Subject", Value: "Split spool roots"},
		{Name: "Content-Type", Value: "text/plain; charset=utf-8"},
	}
	require.NoError(t, headers.Validate())

	err = session.Data(ravenserver.MessageHeaders(headers.ToRaw()), strings.NewReader("corbie-split-spool-roots"))
	require.NoError(t, err)
	require.Len(t, publisher.tasks, 1)

	_, ok := stored.Get(publisher.tasks[0].GetPayload().GetSpoolKey())
	assert.True(t, ok, "the task names the stored copy, not a scratch path")
	assert.NotEmpty(t, publisher.tasks[0].GetPayload().GetSha256())
	var left []string
	require.NoError(t, filepath.WalkDir(scratchDir, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			left = append(left, path)
		}
		return err
	}))
	assert.Empty(t, left, "scratch is cleared once the message is accepted")
	assert.Zero(t, session.capacity.ScratchBytes(), "the transaction gives back every scratch byte it counted")
	queries.AssertExpectations(t)
}

func TestSessionDataDefersWhenPublishFails(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	poolID := uuid.New()
	queries := &dbmocks.MockQuerier{}
	grantTestSendingDomain(queries)
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		ID:             testSendingDomainID,
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetIPPool(mock.Anything, poolID).Return(db.IpPool{ID: poolID, Status: "active"}, nil).Once()
	queries.EXPECT().GetDedicatedIPLease(mock.Anything, db.GetDedicatedIPLeaseParams{TenantID: tenantID, PoolID: poolID}).Return(db.DedicatedIpLease{TenantID: tenantID, PoolID: poolID}, nil).Once()

	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()

	tracer := otel.Tracer("smtp-submission-test")
	ctx, span := tracer.Start(context.Background(), "smtp.submission.test-session")
	defer span.End()

	spoolRoot := t.TempDir()
	publisher := &recordingSubmissionPublisher{failOnCall: 3, err: errors.New("jetstream unavailable")}
	egressPublisher, stored := testEgressPublisher(t, publisher, queries)
	metrics, err := newMetrics(otel.Meter("smtp-submission-test"))
	require.NoError(t, err)
	session := &session{
		logger:     slog.New(slog.DiscardHandler),
		tracer:     tracer,
		ctx:        ctx,
		span:       span,
		sessionID:  uuid.New().String(),
		domain:     "submit.example.test",
		conn:       conn,
		scratchDir: spoolRoot,
		rules:      queries,
		evaluator: routingtest.Script(t, listenerType, `local deps = { pool = { "dev-pool" } }
function handle(mail, corbie)
  return corbie.deliver:dedicated{ pool = "dev-pool" }
end`, map[string]string{"dev-pool": poolID.String()}),
		egressPublisher: egressPublisher,
		metrics:         metrics,
		tenantID:        tenantID,
		listener: db.Listener{
			ID:           listenerID,
			TenantID:     tenantID,
			ListenerType: listenerType,
			StreamType:   "transactional",
		},
		bodyType: ravenserver.Body8BitMIME,
		from:     "sender@example.test",
		to:       []string{"first@example.test", "second@example.test"},
	}

	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: "To", Value: "first@example.test, second@example.test"},
		{Name: "Subject", Value: "Partial publish"},
		{Name: "Content-Type", Value: "text/plain; charset=utf-8"},
	}
	require.NoError(t, headers.Validate())

	err = session.Data(ravenserver.MessageHeaders(headers.ToRaw()), strings.NewReader("corbie-partial-publish"))
	require.Error(t, err)

	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{4, 3, 0}, smtpErr.EnhancedCode)
	assert.Equal(t, "unable to publish egress tasks; support_ref="+session.transactionRef, smtpErr.Message)
	assert.Zero(t, session.acceptedMessages)
	require.NotEmpty(t, publisher.tasks)
	// The stored copy stays: a task that was published still names it, and the retry stores the
	// same key again.
	_, ok := stored.Get(publisher.tasks[0].GetPayload().GetSpoolKey())
	assert.True(t, ok)
	queries.AssertExpectations(t)
}

func TestSessionDataRejectsWhenTaskMessageIDStampingCreatesInvalidHeaders(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	queries := &dbmocks.MockQuerier{}
	grantTestSendingDomain(queries)
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		ID:             testSendingDomainID,
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()

	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()

	tracer := otel.Tracer("smtp-submission-test")
	ctx, span := tracer.Start(context.Background(), "smtp.submission.test-session")
	defer span.End()

	session := &session{
		logger:    slog.New(slog.DiscardHandler),
		tracer:    tracer,
		ctx:       ctx,
		span:      span,
		sessionID: uuid.New().String(),
		domain:    "bad domain",
		conn:      conn,
		// The body is spooled before the header plan, so it needs scratch space.
		scratchDir: t.TempDir(),
		rules:      queries,
		evaluator:  routingtest.Default{},
		tenantID:   tenantID,
		listener: db.Listener{
			ID:           listenerID,
			TenantID:     tenantID,
			ListenerType: listenerType,
			StreamType:   "transactional",
		},
		bodyType: ravenserver.Body7Bit,
		from:     "sender@example.test",
		to:       []string{"first@example.test", "second@example.test"},
	}

	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: "To", Value: "first@example.test, second@example.test"},
		{Name: "Subject", Value: "Launch"},
	}
	require.NoError(t, headers.Validate())

	err := session.Data(ravenserver.MessageHeaders(headers.ToRaw()), strings.NewReader("body"))
	require.Error(t, err)

	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{4, 3, 0}, smtpErr.EnhancedCode)
	assert.Equal(t, "unable to prepare message headers; support_ref="+session.transactionRef, smtpErr.Message)
	assert.Zero(t, session.acceptedMessages)
	queries.AssertExpectations(t)
}

func TestSessionDataClassifiesBodyReadFailures(t *testing.T) {
	tests := []struct {
		name              string
		bodyErr           error
		wantCode          int
		wantEnhanced      ravenserver.EnhancedCode
		wantMessagePrefix string
	}{
		{
			name:              "8-bit data in 7BIT mode is a permanent failure",
			bodyErr:           ravenio.Err8BitIn7BitMode,
			wantCode:          554,
			wantEnhanced:      ravenserver.EnhancedCode{5, 6, 0},
			wantMessagePrefix: "message body is not 7-bit clean",
		},
		{
			name:              "a body over the size limit is a permanent failure",
			bodyErr:           ravenserver.ErrMessageTooLarge,
			wantCode:          552,
			wantEnhanced:      ravenserver.EnhancedCode{5, 3, 4},
			wantMessagePrefix: "message size exceeds limit",
		},
		{
			name:              "other body read failures stay temporary",
			bodyErr:           errors.New("body read interrupted"),
			wantCode:          451,
			wantEnhanced:      ravenserver.EnhancedCode{4, 3, 0},
			wantMessagePrefix: "unable to spool message body",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tenantID := uuid.New()
			listenerID := uuid.New()
			queries := &dbmocks.MockQuerier{}
			grantTestSendingDomain(queries)
			queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
				TenantID:   tenantID,
				DomainName: "example.test",
			}).Return(db.Domain{
				ID:             testSendingDomainID,
				TenantID:       tenantID,
				DomainName:     "example.test",
				Status:         new(verifiedSendingDomainStatus),
				SendingEnabled: true,
			}, nil).Once()

			conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
			defer cleanupConn()

			tracer := otel.Tracer("smtp-submission-test")
			ctx, span := tracer.Start(context.Background(), "smtp.submission.test-session")
			defer span.End()

			session := &session{
				logger:     slog.New(slog.DiscardHandler),
				tracer:     tracer,
				ctx:        ctx,
				span:       span,
				sessionID:  uuid.New().String(),
				domain:     "submit.example.test",
				conn:       conn,
				scratchDir: t.TempDir(),
				rules:      queries,
				evaluator:  routingtest.Default{},
				tenantID:   tenantID,
				listener: db.Listener{
					ID:           listenerID,
					TenantID:     tenantID,
					ListenerType: listenerType,
					StreamType:   "transactional",
				},
				bodyType: ravenserver.Body7Bit,
				from:     "sender@example.test",
				to:       []string{"recipient@example.test"},
			}

			headers := mail.Headers{
				{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
				{Name: "From", Value: "sender@example.test"},
				{Name: "To", Value: "recipient@example.test"},
				{Name: "Subject", Value: "Launch"},
			}
			require.NoError(t, headers.Validate())

			err := session.Data(ravenserver.MessageHeaders(headers.ToRaw()), iotest.ErrReader(tc.bodyErr))
			require.Error(t, err)

			var smtpErr *ravenserver.SMTPError
			require.ErrorAs(t, err, &smtpErr)
			assert.Equal(t, tc.wantCode, smtpErr.Code)
			assert.Equal(t, tc.wantEnhanced, smtpErr.EnhancedCode)
			assert.Truef(t, strings.HasPrefix(smtpErr.Message, tc.wantMessagePrefix), "message %q does not start with %q", smtpErr.Message, tc.wantMessagePrefix)
			assert.Zero(t, session.acceptedMessages)
			queries.AssertExpectations(t)
		})
	}
}

// recordingSubmissionPublisher records publishes. It is safe for the
// concurrent task publishes the egress publisher makes.
type recordingSubmissionPublisher struct {
	mu                sync.Mutex
	subjects          []string
	tasks             []*events.SmtpEgressTask
	acceptanceBatches []*events.MailEventBatch
	failOnCall        int
	err               error
	publishCalls      int
}

func (p *recordingSubmissionPublisher) Publish(ctx context.Context, subject string, msg proto.Message, _ ...messaging.PublishOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.publishCalls++
	if batch, ok := msg.(*events.MailEventBatch); ok {
		p.acceptanceBatches = append(p.acceptanceBatches, proto.Clone(batch).(*events.MailEventBatch))
	}
	task, ok := msg.(*events.SmtpEgressTask)
	if !ok {
		if p.failOnCall > 0 && p.publishCalls == p.failOnCall {
			if p.err != nil {
				return p.err
			}
			return errors.New("submission publish failed")
		}
		return nil
	}
	p.subjects = append(p.subjects, subject)
	p.tasks = append(p.tasks, proto.Clone(task).(*events.SmtpEgressTask))
	if p.failOnCall > 0 && p.publishCalls == p.failOnCall {
		if p.err != nil {
			return p.err
		}
		return errors.New("submission publish failed")
	}
	return nil
}

func newAuthenticatedSubmissionTestConn(t *testing.T) (*ravenserver.Conn, func()) {
	t.Helper()

	serverSide, clientSide := net.Pipe()
	conn := &ravenserver.Conn{}
	setSubmissionTestConnField(t, conn, "ctx", context.Background())
	setSubmissionTestConnField(t, conn, "conn", serverSide)
	setSubmissionTestConnField(t, conn, "tlsState", &tls.ConnectionState{Version: tls.VersionTLS13})
	setSubmissionTestConnField(t, conn, "authenticated", true)
	conn.SetAuthIdentity("crb_test_identity")

	cleanup := func() {
		_ = serverSide.Close()
		_ = clientSide.Close()
	}
	return conn, cleanup
}

func setSubmissionTestConnField(t *testing.T, conn *ravenserver.Conn, fieldName string, value any) {
	t.Helper()

	field := reflect.ValueOf(conn).Elem().FieldByName(fieldName)
	require.Truef(t, field.IsValid(), "field %s not found", fieldName)
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.ValueOf(value))
}

// testSendingDomainID is the ID of the verified sending domain the tests' stores return.
var testSendingDomainID = uuid.MustParse("6d7f3a52-3f0e-4c1b-9a51-2c9f1e7d4b10")

// grantTestSendingDomain grants the test sending domain to whichever listener asks, as a listener
// set up to send from it would be.
func grantTestSendingDomain(queries *dbmocks.MockQuerier) {
	queries.EXPECT().ListSubmissionListenerDomainGrants(mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, listenerID uuid.UUID) ([]db.ListSubmissionListenerDomainGrantsRow, error) {
			return []db.ListSubmissionListenerDomainGrantsRow{{ListenerID: listenerID, DomainID: testSendingDomainID}}, nil
		}).Maybe()
}
