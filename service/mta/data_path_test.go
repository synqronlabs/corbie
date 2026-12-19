// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	mailpolicy "corbie.sh/routing/policy"
	"corbie.sh/routing/runtime/routingtest"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"
	"github.com/synqronlabs/raven/spf"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	messagingmocks "corbie.sh/bus/mocks"
	"corbie.sh/config"
	"corbie.sh/mail/feedbacktoken"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/mail/srs"
	mailnotify "corbie.sh/notify"
	"corbie.sh/rspamd"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

func newMTADataPathPublisher(tb testing.TB) *messagingmocks.MockPublisher {
	tb.Helper()
	publisher := messagingmocks.NewMockPublisher(tb)
	publisher.EXPECT().Publish(mock.Anything, config.DefaultLedgerWriterSubject, mock.Anything, mock.Anything).Return(nil).Maybe()
	publisher.EXPECT().Publish(mock.Anything, config.DefaultLedgerWriterBatchSubject, mock.Anything, mock.Anything).Return(nil).Maybe()
	return publisher
}

func TestSessionDataAcceptsSingleDropContext(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:                    listenerID,
		ListenerType:          "mta",
		StreamType:            "transactional",
		RspamdScanningEnabled: true,
	}, nil).Once()

	tenantID := uuid.New()
	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route: db.InboundRoute{
			TenantID:      tenantID,
			MtaListenerID: listenerID,
			DomainName:    "example.test",
		},
	})
	var acceptanceBatch *events.MailEventBatch
	publisher := messagingmocks.NewMockPublisher(t)
	publisher.EXPECT().Publish(mock.Anything, config.DefaultLedgerWriterBatchSubject, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, message protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
			batch, ok := message.(*events.MailEventBatch)
			require.True(t, ok)
			acceptanceBatch = proto.Clone(batch).(*events.MailEventBatch)
			return nil
		}).Once()
	sess.publisher = publisher

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: hello\r\n"), strings.NewReader("hello world"))
	require.NoError(t, err)
	assert.Equal(t, 1, sess.acceptedMessages)
	require.NotNil(t, acceptanceBatch)
	require.Len(t, acceptanceBatch.GetEvents(), 1)
	assert.Equal(t, events.MailEventType_MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED, acceptanceBatch.GetEvents()[0].GetEventType())
	assert.Equal(t, acceptanceBatch.GetBatchId(), acceptanceBatch.GetEvents()[0].GetMessageRef())
	assert.Equal(t, "message_ref="+acceptanceBatch.GetBatchId(), sess.DataSuccessResponse())
	sess.Reset()
	assert.Empty(t, sess.DataSuccessResponse())
}

func TestSessionDataReturnsTemporaryFailureWhenAcceptanceFactCannotPublish(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
		StreamType:   "transactional",
	}, nil).Once()
	tenantID := uuid.New()
	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route: db.InboundRoute{
			TenantID:      tenantID,
			MtaListenerID: listenerID,
			DomainName:    "example.test",
		},
	})
	traceProvider := sdktrace.NewTracerProvider()
	t.Cleanup(func() { require.NoError(t, traceProvider.Shutdown(context.Background())) })
	ctx, parentSpan := traceProvider.Tracer("smtp-mta-test").Start(context.Background(), "test")
	t.Cleanup(func() { parentSpan.End() })
	sess.ctx = ctx
	sess.tracer = traceProvider.Tracer("smtp-mta-test")
	ctx, cancel := context.WithCancel(ctx)
	sess.ctx = ctx
	publisher := messagingmocks.NewMockPublisher(t)
	publisher.EXPECT().Publish(mock.Anything, config.DefaultLedgerWriterBatchSubject, mock.Anything, mock.Anything).
		RunAndReturn(func(context.Context, string, protoreflect.ProtoMessage, ...messaging.PublishOption) error {
			cancel()
			return errors.New("ledger unavailable")
		}).Once()
	sess.publisher = publisher
	var logs bytes.Buffer
	sess.logger = slog.New(slog.NewJSONHandler(&logs, nil))

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: hello\r\n"), strings.NewReader("hello world"))

	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	require.NotEmpty(t, sess.transactionRef)
	assert.Equal(t, "unable to record accepted message; support_ref="+sess.transactionRef, smtpErr.Message)
	var supportLogs []map[string]any
	decoder := json.NewDecoder(&logs)
	for decoder.More() {
		var record map[string]any
		require.NoError(t, decoder.Decode(&record))
		if record["support_ref"] == sess.transactionRef {
			supportLogs = append(supportLogs, record)
		}
	}
	require.Len(t, supportLogs, 1)
	assert.Equal(t, sess.transactionRef, supportLogs[0]["support_ref"])
	assert.Equal(t, "acceptance_publish_failed", supportLogs[0]["reason"])
	assert.Contains(t, supportLogs[0]["err"], "ledger unavailable")
	assert.NotContains(t, supportLogs[0]["err"], "unable to record accepted message")
	assert.NotEmpty(t, supportLogs[0]["trace_id"])
	assert.Equal(t, float64(1), supportLogs[0]["recipient_count"])
	assert.Equal(t, float64(len([]byte("From: sender@example.net\r\nSubject: hello\r\n"))), supportLogs[0]["header_bytes"])
	assert.Equal(t, float64(len("hello world")), supportLogs[0]["body_bytes"])
	assert.Equal(t, tenantID.String(), supportLogs[0]["tenant_id"])
	assert.Equal(t, listenerID.String(), supportLogs[0]["listener_id"])
	assert.Empty(t, sess.DataSuccessResponse())
	assert.Zero(t, sess.acceptedMessages)
}

func TestSessionDataRejectsSingleRejectContext(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
	}, nil).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route: db.InboundRoute{
			TenantID:      uuid.New(),
			MtaListenerID: listenerID,
			DomainName:    "example.test",
		},
	})
	sess.evaluator = routingtest.Script(t, "mta", `function handle(mail, corbie)
  return corbie.reject{ code = 554, enhanced = "5.7.23", text = "tenant policy violation" }
end`, nil)

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: blocked\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 554, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{5, 7, 23}, smtpErr.EnhancedCode)
	assert.Equal(t, 0, sess.acceptedMessages)
}

// A deferral from any recipient context answers the whole transaction with a
// temporary failure before anything is published, so the sender retries and no
// side effect can run twice.
func TestSessionDataDefersTransactionWhenAContextDefers(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{ID: listenerID, ListenerType: "mta"}, nil).Twice()

	route := db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"}
	sess := newDataTestSession(t, queries,
		acceptedRecipient{address: "ok@example.test", route: route},
		acceptedRecipient{address: "later@example.test", route: route},
	)
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { storage = { "archive" } }
function handle(mail, corbie)
  corbie.archive:s3{ ref = "archive", key = "a/" .. mail.message.ref .. ".eml" }
  if mail.envelope.rcpt == "later@example.test" then
    return corbie.defer{ code = 452, text = "risk service unavailable" }
  end
end`, nil)

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: later\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 452, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{4, 3, 0}, smtpErr.EnhancedCode)
	assert.Contains(t, smtpErr.Message, "risk service unavailable")
	assert.Equal(t, 0, sess.acceptedMessages)
}

func TestSessionDataPublishesRawFeedbackReport(t *testing.T) {
	token := "kid.nonce.sig"
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetFeedbackDeliveryRefByTokenHash(mock.Anything, feedbacktoken.DeliveryTokenHash(token)).
		Return(db.FeedbackDeliveryRef{
			TokenHash:     feedbacktoken.DeliveryTokenHash(token),
			BounceAddress: "b+" + token + "@bounces.example.test",
		}, nil).Once()
	publisher := messagingmocks.NewMockPublisher(t)
	var reportID string
	publisher.EXPECT().Publish(mock.Anything, config.DefaultSMTPFeedbackRawSubject, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, subject string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
			report, ok := msg.(*events.RawFeedbackReport)
			require.True(t, ok)
			assert.Equal(t, config.DefaultSMTPFeedbackRawSubject, subject)
			assert.Equal(t, []string{"b+" + token + "@bounces.example.test"}, report.GetRcptTo())
			assert.Contains(t, string(report.GetRawRfc822()), "Subject: DSN")
			reportID = report.GetReportId()
			return nil
		}).Once()
	sess := newDataTestSession(t, queries)
	sess.publisher = publisher

	err := sess.Rcpt("b+"+token+"@bounces.example.test", nil)
	require.NoError(t, err)
	err = sess.Data([]byte("From: mailer-daemon@example.net\r\nSubject: DSN\r\n"), strings.NewReader("not necessarily valid MIME"))
	require.NoError(t, err)
	assert.Equal(t, "message_ref="+reportID, sess.DataSuccessResponse())
}

func TestSessionDataReturnsAuthenticatedSRSBounce(t *testing.T) {
	now := time.Now().UTC()
	rewriter, err := srs.New("forward.example.test", []byte(strings.Repeat("a", 32)))
	require.NoError(t, err)
	tenantID := uuid.New()
	listenerID := uuid.New()
	taskID := uuid.New()
	srsAddress, tokenHash, err := rewriter.ForwardOpaque("sender@example.net", tenantID.String()+"/"+taskID.String(), now)
	require.NoError(t, err)

	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetForwardingSRSRefByTokenHash(mock.Anything, tokenHash).Return(db.ForwardingSrsRef{
		TokenHash:          tokenHash,
		TenantID:           tenantID,
		ListenerID:         listenerID,
		TaskID:             taskID,
		StreamType:         "system",
		OriginalMailFrom:   "sender@example.net",
		SrsAddress:         srsAddress,
		ForwardRecipient:   "owner@example.org",
		ExternalDsnAllowed: true,
		MessageRef:         "message-ref",
		ExpiresAt:          now.Add(srs.Validity),
	}, nil).Once()
	poolID := uuid.New()
	queries.EXPECT().ListIPPoolsByStreamType(mock.Anything, "system").Return([]db.ListIPPoolsByStreamTypeRow{{
		IpPool:          db.IpPool{ID: poolID, Weight: 1, StreamType: "system"},
		EffectiveWeight: 1,
	}}, nil).Once()

	var outboxParams db.InsertSRSReturnReceiptAndOutboxParams
	queries.EXPECT().InsertSRSReturnReceiptAndOutbox(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, params db.InsertSRSReturnReceiptAndOutboxParams) (bool, error) {
		outboxParams = params
		return true, nil
	}).Once()

	sess := newDataTestSession(t, queries)
	sess.forwardingSRS = rewriter
	sess.forwardingDomain = "forward.example.test"
	var logs bytes.Buffer
	sess.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	require.NoError(t, sess.Mail("<>", nil))
	require.NoError(t, sess.Rcpt(srsAddress, nil))

	headers := []byte("From: mailer-daemon@example.org\r\nSubject: delivery status\r\nContent-Type: multipart/report; report-type=delivery-status; boundary=dsn\r\n")
	body := "--dsn\r\nContent-Type: text/plain\r\n\r\nDelivery failed.\r\n--dsn\r\nContent-Type: message/delivery-status\r\n\r\nReporting-MTA: dns; mx.example.org\r\n\r\nFinal-Recipient: rfc822;owner@example.org\r\nAction: failed\r\nStatus: 5.1.1\r\nDiagnostic-Code: smtp; 550 mailbox unavailable\r\n\r\n--dsn--\r\n"
	err = sess.Data(headers, strings.NewReader(body))
	require.NoError(t, err)
	assert.Equal(t, "support_ref="+sess.transactionRef, sess.DataSuccessResponse())
	var supportLogs []map[string]any
	decoder := json.NewDecoder(&logs)
	for decoder.More() {
		var record map[string]any
		require.NoError(t, decoder.Decode(&record))
		if record["support_ref"] == sess.transactionRef {
			supportLogs = append(supportLogs, record)
		}
	}
	require.Len(t, supportLogs, 1)
	assert.Equal(t, "srs_return_accepted", supportLogs[0]["reason"])
	assert.Equal(t, "accepted", supportLogs[0]["outcome"])
	assert.Equal(t, float64(1), supportLogs[0]["recipient_count"])
	require.True(t, outboxParams.CreateOutbox)
	var publishedTask events.SmtpEgressTask
	require.NoError(t, proto.Unmarshal(outboxParams.OutboxTaskPayload, &publishedTask))
	assert.Equal(t, tenantID.String(), publishedTask.GetMetadata().GetTenantId())
	assert.Equal(t, listenerID.String(), publishedTask.GetMetadata().GetListenerId())
	assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_SRS_RETURN, publishedTask.GetMetadata().GetRoutingDecision().GetTerminalAction())
	assert.Equal(t, taskID.String(), publishedTask.GetMetadata().GetCorrelationTaskId())
	assert.Equal(t, events.MailStreamType_MAIL_STREAM_TYPE_SYSTEM, publishedTask.GetMetadata().GetMailStreamType())
	assert.Equal(t, events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PASSTHROUGH, publishedTask.GetSigningPolicy())
	assert.Equal(t, "<>", publishedTask.GetPayload().GetEnvelope().GetMailFrom())
	require.Len(t, publishedTask.GetPayload().GetEnvelope().GetRcptTo(), 1)
	assert.Equal(t, "sender@example.net", publishedTask.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())
	var receiptEvent events.MailEvent
	require.NoError(t, proto.Unmarshal(outboxParams.LedgerEventPayload, &receiptEvent))
	assert.Equal(t, taskID.String(), receiptEvent.GetTaskId())
	assert.Equal(t, events.MailEventType_MAIL_EVENT_TYPE_FEEDBACK_DSN_RECEIVED, receiptEvent.GetEventType())
}

func TestSessionDataAcceptsAndAuditsMalformedSRSReturn(t *testing.T) {
	now := time.Now().UTC()
	rewriter, err := srs.New("forward.example.test", []byte(strings.Repeat("a", 32)))
	require.NoError(t, err)
	tenantID := uuid.New()
	listenerID := uuid.New()
	taskID := uuid.New()
	srsAddress, tokenHash, err := rewriter.ForwardOpaque("sender@example.net", tenantID.String()+"/"+taskID.String(), now)
	require.NoError(t, err)

	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetForwardingSRSRefByTokenHash(mock.Anything, tokenHash).Return(db.ForwardingSrsRef{
		TokenHash: tokenHash, TenantID: tenantID, ListenerID: listenerID, TaskID: taskID,
		StreamType: "system", OriginalMailFrom: "sender@example.net", SrsAddress: srsAddress,
		ForwardRecipient: "owner@example.org", ExternalDsnAllowed: true,
		MessageRef: "message-ref", ExpiresAt: now.Add(srs.Validity),
	}, nil).Once()
	var receipt db.InsertSRSReturnReceiptAndOutboxParams
	queries.EXPECT().InsertSRSReturnReceiptAndOutbox(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, params db.InsertSRSReturnReceiptAndOutboxParams) (bool, error) {
		receipt = params
		return true, nil
	}).Once()

	sess := newDataTestSession(t, queries)
	sess.forwardingSRS = rewriter
	sess.forwardingDomain = "forward.example.test"
	require.NoError(t, sess.Mail("<>", nil))
	require.NoError(t, sess.Rcpt(srsAddress, nil))
	require.NoError(t, sess.Data(
		[]byte("From: mailer-daemon@example.org\r\nContent-Type: multipart/report; report-type=delivery-status\r\n"),
		strings.NewReader("not a multipart report"),
	))
	assert.Equal(t, "malformed", receipt.Disposition)
	assert.Empty(t, receipt.OutboxTaskPayload)
	assert.NotEmpty(t, receipt.LedgerEventPayload)
}

// A return is stored before its receipt decides whether to send it. A duplicate's object is left to
// expire with the spool's maximum age, and scratch is empty either way.
func TestSessionDataStoresSRSReturnBeforeItsReceipt(t *testing.T) {
	now := time.Now().UTC()
	rewriter, err := srs.New("forward.example.test", []byte(strings.Repeat("a", 32)))
	require.NoError(t, err)
	tenantID := uuid.New()
	listenerID := uuid.New()
	taskID := uuid.New()
	srsAddress, tokenHash, err := rewriter.ForwardOpaque("sender@example.net", tenantID.String()+"/"+taskID.String(), now)
	require.NoError(t, err)

	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetForwardingSRSRefByTokenHash(mock.Anything, tokenHash).Return(db.ForwardingSrsRef{
		TokenHash: tokenHash, TenantID: tenantID, ListenerID: listenerID, TaskID: taskID,
		StreamType: "system", OriginalMailFrom: "sender@example.net", SrsAddress: srsAddress,
		ForwardRecipient: "owner@example.org", ExternalDsnAllowed: true,
		MessageRef: "message-ref", ExpiresAt: now.Add(srs.Validity),
	}, nil).Once()
	queries.EXPECT().ListIPPoolsByStreamType(mock.Anything, "system").Return([]db.ListIPPoolsByStreamTypeRow{{
		IpPool: db.IpPool{ID: uuid.New(), Weight: 1, StreamType: "system"}, EffectiveWeight: 1,
	}}, nil).Once()
	var receipt db.InsertSRSReturnReceiptAndOutboxParams
	queries.EXPECT().InsertSRSReturnReceiptAndOutbox(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, params db.InsertSRSReturnReceiptAndOutboxParams) (bool, error) {
		receipt = params
		return false, nil
	}).Once()

	sess := newDataTestSession(t, queries)
	sess.forwardingSRS = rewriter
	sess.forwardingDomain = "forward.example.test"
	require.NoError(t, sess.Mail("<>", nil))
	require.NoError(t, sess.Rcpt(srsAddress, nil))
	headers := []byte("From: mailer-daemon@example.org\r\nContent-Type: multipart/report; report-type=delivery-status; boundary=dsn\r\n")
	body := "--dsn\r\nContent-Type: message/delivery-status\r\n\r\nReporting-MTA: dns; mx.example.org\r\n\r\nFinal-Recipient: rfc822;owner@example.org\r\nAction: failed\r\nStatus: 5.1.1\r\n\r\n--dsn--\r\n"
	require.NoError(t, sess.Data(headers, strings.NewReader(body)))

	var task events.SmtpEgressTask
	require.NoError(t, proto.Unmarshal(receipt.OutboxTaskPayload, &task))
	stored, err := storedMessage(t, sess, task.GetPayload())
	require.NoError(t, err)
	assert.Equal(t, int64(len(stored)), task.GetPayload().GetSizeBytes())
	assert.Contains(t, string(stored), "Final-Recipient: rfc822;owner@example.org")
	assert.Regexp(t, `^`+tenantID.String()+`/`, task.GetPayload().GetSpoolKey())
	assertNoFiles(t, sess.scratchRoot())
}

func TestSessionRejectsSRSReturnWithNonNullSender(t *testing.T) {
	rewriter, err := srs.New("forward.example.test", []byte(strings.Repeat("a", 32)))
	require.NoError(t, err)
	srsAddress, _, err := rewriter.ForwardOpaque("sender@example.net", "tenant/task", time.Now())
	require.NoError(t, err)

	sess := newDataTestSession(t, dbmocks.NewMockQuerier(t))
	sess.forwardingSRS = rewriter
	sess.forwardingDomain = "forward.example.test"
	require.NoError(t, sess.Mail("attacker@example.org", nil))

	err = sess.Rcpt(srsAddress, nil)
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
}

func TestSessionSuppressesSRSBounceForUnauthenticatedReversePath(t *testing.T) {
	now := time.Now().UTC()
	rewriter, err := srs.New("forward.example.test", []byte(strings.Repeat("a", 32)))
	require.NoError(t, err)
	tenantID := uuid.New()
	listenerID := uuid.New()
	taskID := uuid.New()
	srsAddress, tokenHash, err := rewriter.ForwardOpaque("forged@example.net", tenantID.String()+"/"+taskID.String(), now)
	require.NoError(t, err)
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetForwardingSRSRefByTokenHash(mock.Anything, tokenHash).Return(db.ForwardingSrsRef{
		TokenHash:          tokenHash,
		TenantID:           tenantID,
		ListenerID:         listenerID,
		TaskID:             taskID,
		StreamType:         "system",
		OriginalMailFrom:   "forged@example.net",
		SrsAddress:         srsAddress,
		ForwardRecipient:   "owner@example.org",
		ExternalDsnAllowed: false,
		MessageRef:         "message-ref",
		ExpiresAt:          now.Add(srs.Validity),
	}, nil).Once()
	var receipt db.InsertSRSReturnReceiptAndOutboxParams
	queries.EXPECT().InsertSRSReturnReceiptAndOutbox(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, params db.InsertSRSReturnReceiptAndOutboxParams) (bool, error) {
		receipt = params
		return true, nil
	}).Once()
	sess := newDataTestSession(t, queries)
	sess.forwardingSRS = rewriter
	sess.forwardingDomain = "forward.example.test"
	require.NoError(t, sess.Mail("<>", nil))
	require.NoError(t, sess.Rcpt(srsAddress, nil))
	headers := []byte("From: mailer-daemon@example.org\r\nContent-Type: multipart/report; report-type=delivery-status; boundary=dsn\r\n")
	body := "--dsn\r\nContent-Type: message/delivery-status\r\n\r\nReporting-MTA: dns; mx.example.org\r\n\r\nFinal-Recipient: rfc822;owner@example.org\r\nAction: failed\r\nStatus: 5.1.1\r\n\r\n--dsn--\r\n"

	require.NoError(t, sess.Data(headers, strings.NewReader(body)))
	assert.Equal(t, "unauthenticated", receipt.Disposition)
	assert.True(t, receipt.CreateOutbox)
	assert.Empty(t, receipt.OutboxTaskPayload)
	assert.NotEmpty(t, receipt.LedgerEventPayload)
}

func TestSessionDataRejectsSingleContextWithDefaultRejectPayload(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
	}, nil).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route: db.InboundRoute{
			TenantID:      uuid.New(),
			MtaListenerID: listenerID,
			DomainName:    "example.test",
		},
	})
	sess.evaluator = routingtest.Script(t, "mta", `function handle(mail, corbie)
  return corbie.reject{}
end`, nil)

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: blocked\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, mailpolicy.DefaultRejectCode, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{5, 7, 1}, smtpErr.EnhancedCode)
	assert.Equal(t, mailpolicy.DefaultRejectText, smtpErr.Message)
	assert.Equal(t, 0, sess.acceptedMessages)
}

func TestSessionDataSuppressesRejectedSiblingContext(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
		StreamType:   "transactional",
	}, nil).Twice()
	var rejectedOutcome db.UpsertMTARecipientOutcomeParams
	queries.EXPECT().UpsertMTARecipientOutcome(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, params db.UpsertMTARecipientOutcomeParams) (db.MtaRecipientOutcome, error) {
		rejectedOutcome = params
		return db.MtaRecipientOutcome{}, nil
	}).Once()
	publisher := messagingmocks.NewMockPublisher(t)
	publisher.EXPECT().Publish(mock.Anything, config.DefaultLedgerWriterSubject, mock.MatchedBy(func(message protoreflect.ProtoMessage) bool {
		event, ok := message.(*events.MailEvent)
		return ok && event.GetEventType() == events.MailEventType_MAIL_EVENT_TYPE_MESSAGE_RECIPIENT_REJECTED
	}), mock.Anything).Return(nil).Once()
	publisher.EXPECT().Publish(mock.Anything, config.DefaultLedgerWriterBatchSubject, mock.Anything, mock.Anything).Return(nil).Once()

	sess := newDataTestSession(
		t,
		queries,
		acceptedRecipient{address: "allowed@example.test", route: db.InboundRoute{TenantID: uuid.New(), MtaListenerID: listenerID, DomainName: "example.test"}},
		acceptedRecipient{address: "blocked@example.test", route: db.InboundRoute{TenantID: uuid.New(), MtaListenerID: listenerID, DomainName: "example.test"}},
	)
	sess.evaluator = routingtest.Script(t, "mta", `function handle(mail, corbie)
  if mail.envelope.rcpt == "blocked@example.test" then
    return corbie.reject{ text = "blocked", reason = "recipient policy" }
  end
end`, nil)
	sess.publisher = publisher
	transport := &notificationRecorder{}
	notifications, err := mailnotify.NewPublisher(transport, func(context.Context, string, string) (bool, error) { return true, nil })
	require.NoError(t, err)
	builder, err := mailnotify.BuilderFromConfig(config.MailNotify{
		RawMessageBaseURL: "https://raw.example.test", TokenIssuer: "corbie-test", TokenAudience: "raw-message-test",
		TokenTTLSeconds: int((25 * time.Hour).Seconds()),
		Signing:         config.HMACKeyRing{ActiveKID: "key-1", Keys: []config.HMACKey{{KID: "key-1", Secret: "test-signing-key-with-enough-bytes-for-hmac"}}},
	})
	require.NoError(t, err)
	sess.notifications = mailnotify.ProducerOptions{Builder: builder, Publisher: notifications}

	err = sess.Data([]byte("From: sender@example.net\r\nSubject: mixed\r\n"), strings.NewReader("hello world"))
	require.NoError(t, err)
	assert.Equal(t, 1, sess.acceptedMessages)
	assert.Equal(t, "mixed_suppressed", rejectedOutcome.Disposition)
	assert.Equal(t, "example.test", rejectedOutcome.RecipientDomain)
	assert.Equal(t, "recipient policy", rejectedOutcome.AuditReason)
	require.Equal(t, 1, transport.calls, "only the allowed recipient gets an accepted event")
	var payload mailnotify.RequestPayload
	require.NoError(t, json.Unmarshal(transport.body, &payload))
	assert.Equal(t, []string{"allowed@example.test"}, payload.Envelope.RcptTo)
	assert.Equal(t, "sender@example.net", payload.Envelope.MailFrom, "an MTA accepted event reports the client's MAIL FROM")
	assert.Empty(t, payload.Envelope.ReturnPath, "an MTA accepted event has no return_path")
	assert.Equal(t, 1, storedMessageCount(t, sess), "no raw copy is stored for the suppressed recipient")
}

func TestSessionDataRejectsWhenAllContextsReject(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
	}, nil).Twice()

	sess := newDataTestSession(
		t,
		queries,
		acceptedRecipient{address: "first@example.test", route: db.InboundRoute{TenantID: uuid.New(), MtaListenerID: listenerID, DomainName: "example.test"}},
		acceptedRecipient{address: "second@example.test", route: db.InboundRoute{TenantID: uuid.New(), MtaListenerID: listenerID, DomainName: "example.test"}},
	)
	sess.evaluator = routingtest.Script(t, "mta", `function handle(mail, corbie)
  return corbie.reject{ text = "blocked" }
end`, nil)

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: all blocked\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, 0, sess.acceptedMessages)
}

func TestSessionDataKeeps8BitMIMEBodyTypeFor8BitBody(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	publisher := newMTADataPathPublisher(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	rawHeaders := []byte("From: sender@example.net\r\nSubject: relay\r\n")
	rawBody := "hello wörld"
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
		StreamType:   "transactional",
	}, nil).Once()

	var publishedTask *events.SmtpEgressTask
	publisher.EXPECT().Publish(mock.Anything, testRelayPoolSubject, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, _ string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		task, ok := msg.(*events.SmtpEgressTask)
		require.True(t, ok)
		publishedTask = task
		return nil
	}).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { relay = { "relay-primary" } }
function handle(mail, corbie)
  return corbie.relay:smtp{ ref = "relay-primary" }
end`, nil)
	sess.publisher = publisher
	sess.bodyType = ravenserver.Body8BitMIME

	err := sess.Data(rawHeaders, strings.NewReader(rawBody))
	require.NoError(t, err)
	require.NotNil(t, publishedTask)
	// The declared 8BITMIME body is genuinely 8-bit, so the requirement stands.
	assert.Equal(t, events.BodyType_BODY_TYPE_8BITMIME, publishedTask.GetPayload().GetEnvelope().GetBodyType())
}

func TestSessionDataPublishesSMTPRelayTask(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	publisher := newMTADataPathPublisher(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	rawHeaders := []byte("From: sender@example.net\r\nSubject: relay\r\n")
	rawBody := "hello world"
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
		StreamType:   "transactional",
	}, nil).Once()

	var publishedTask *events.SmtpEgressTask
	publisher.EXPECT().Publish(mock.Anything, testRelayPoolSubject, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, subject string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		assert.Equal(t, testRelayPoolSubject, subject)
		task, ok := msg.(*events.SmtpEgressTask)
		require.True(t, ok)
		publishedTask = task
		return nil
	}).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		options: ravenserver.RcptOptions{
			Notify:            []ravenserver.DSNNotify{ravenserver.DSNNotifyFailure, ravenserver.DSNNotifyDelay},
			OriginalRecipient: "rfc822;user@example.test",
		},
		route: db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { relay = { "relay-primary" } }
function handle(mail, corbie)
  return corbie.relay:smtp{ ref = "relay-primary" }
end`, nil)
	sess.publisher = publisher
	sess.bodyType = ravenserver.Body8BitMIME
	sess.requiresUTF8 = true
	sess.requireTLS = true
	sess.deliveryBy = &ravenserver.DeliveryBy{Seconds: 900, Mode: ravenserver.DeliveryByModeReturn, Trace: true}
	sess.dsnReturn = ravenserver.DSNReturnFull
	sess.dsnEnvelopeID = "dsn-envelope-123"

	err := sess.Data(rawHeaders, strings.NewReader(rawBody))
	require.NoError(t, err)
	require.NotNil(t, publishedTask)
	assert.Equal(t, 1, sess.acceptedMessages)
	assert.Equal(t, tenantID.String(), publishedTask.GetMetadata().GetTenantId())
	assert.Equal(t, listenerID.String(), publishedTask.GetMetadata().GetListenerId())
	assert.NotEmpty(t, publishedTask.GetMetadata().GetTaskId())
	require.NotNil(t, publishedTask.GetMetadata().GetRoutingDecision())
	assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY, publishedTask.GetMetadata().GetRoutingDecision().GetTerminalAction())
	assert.False(t, publishedTask.GetMetadata().GetRoutingDecision().GetUsedListenerDefault(), "an explicit script terminal is not the listener default")
	require.NotNil(t, publishedTask.GetPayload())
	// The client declared BODY=8BITMIME and asserted SMTPUTF8 on MAIL FROM, but
	// the accepted message is ASCII, so neither requirement is promoted onto
	// the egress task.
	assert.Equal(t, events.BodyType_BODY_TYPE_7BIT, publishedTask.GetPayload().GetEnvelope().GetBodyType())
	assert.False(t, publishedTask.GetPayload().GetEnvelope().GetRequiresSmtputf8())
	assert.True(t, publishedTask.GetPayload().GetEnvelope().GetRequireTls())
	require.NotNil(t, publishedTask.GetPayload().GetEnvelope().GetDeliveryBy())
	assert.EqualValues(t, 900, publishedTask.GetPayload().GetEnvelope().GetDeliveryBy().GetSeconds())
	assert.Equal(t, events.DeliveryByMode_DELIVERY_BY_MODE_RETURN, publishedTask.GetPayload().GetEnvelope().GetDeliveryBy().GetMode())
	assert.True(t, publishedTask.GetPayload().GetEnvelope().GetDeliveryBy().GetTrace())
	assert.Equal(t, events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_FORWARD, publishedTask.GetSigningPolicy())
	require.NotNil(t, publishedTask.GetArcSealContext())
	assert.Equal(t, "sender@example.net", publishedTask.GetPayload().GetEnvelope().GetMailFrom())
	require.Len(t, publishedTask.GetPayload().GetEnvelope().GetRcptTo(), 1)
	assert.Equal(t, "user@example.test", publishedTask.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())
	assert.Equal(t, []events.DsnNotify{events.DsnNotify_DSN_NOTIFY_FAILURE, events.DsnNotify_DSN_NOTIFY_DELAY}, publishedTask.GetPayload().GetEnvelope().GetRcptTo()[0].GetDsnNotify())
	assert.Equal(t, "rfc822;user@example.test", publishedTask.GetPayload().GetEnvelope().GetRcptTo()[0].GetDsnOrcpt())
	require.NotNil(t, publishedTask.GetPayload().GetEnvelope().GetDsn())
	assert.Equal(t, events.DsnRet_DSN_RET_FULL, publishedTask.GetPayload().GetEnvelope().GetDsn().GetRet())
	assert.Equal(t, "dsn-envelope-123", publishedTask.GetPayload().GetEnvelope().GetDsn().GetEnvid())
	require.NotNil(t, publishedTask.GetDeliveryTarget())
	require.NotNil(t, publishedTask.GetDeliveryTarget().GetSmarthostRelay())
	assert.Equal(t, "relay-primary", publishedTask.GetDeliveryTarget().GetSmarthostRelay().GetRelayRef())

	rendered, readErr := storedMessage(t, sess, publishedTask.GetPayload())
	require.NoError(t, readErr)
	assert.True(t, bytes.Equal(buildRawMessage(rawHeaders, []byte(rawBody)), rendered))
}

func TestSessionDataPublishesSMTPRelayTaskWithDedicatedPool(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	publisher := newMTADataPathPublisher(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	poolID := uuid.New()
	rawHeaders := []byte("From: sender@example.net\r\nSubject: relay\r\n")
	rawBody := "hello world"
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
		StreamType:   "transactional",
	}, nil).Once()

	queries.EXPECT().GetIPPoolDeliveryAuthorization(mock.Anything, db.GetIPPoolDeliveryAuthorizationParams{TenantID: tenantID, PoolID: poolID}).
		Return(db.GetIPPoolDeliveryAuthorizationRow{IsDedicated: true, Status: "active", TenantOwnsPool: true}, nil).Once()

	var publishedTask *events.SmtpEgressTask
	publisher.EXPECT().Publish(mock.Anything, smtpEgressPoolSubjectPrefix+poolID.String(), mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, _ string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		task, ok := msg.(*events.SmtpEgressTask)
		require.True(t, ok)
		publishedTask = task
		return nil
	}).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { relay = { "relay-primary" }, pool = { "pool-a" } }
function handle(mail, corbie)
  return corbie.relay:smtp{ ref = "relay-primary", pool = "pool-a" }
end`, map[string]string{"pool-a": poolID.String()})
	sess.publisher = publisher

	err := sess.Data(rawHeaders, strings.NewReader(rawBody))
	require.NoError(t, err)
	require.NotNil(t, publishedTask)
	assert.Equal(t, 1, sess.acceptedMessages)
	require.NotNil(t, publishedTask.GetDeliveryTarget())
	require.NotNil(t, publishedTask.GetDeliveryTarget().GetSmarthostRelay())
	assert.Equal(t, "relay-primary", publishedTask.GetDeliveryTarget().GetSmarthostRelay().GetRelayRef())
}

// A relay script names a pool that was leased when it was published; delivery checks again, so a
// pool that is no longer the workspace's or no longer active defers the message instead of
// sending through it.
func TestSessionDataDefersARelayThroughAPoolTheWorkspaceCannotUse(t *testing.T) {
	cases := map[string]db.GetIPPoolDeliveryAuthorizationRow{
		"leased to another workspace": {IsDedicated: true, Status: "active", TenantOwnsPool: false},
		"not active":                  {IsDedicated: true, Status: "draining", TenantOwnsPool: true},
	}
	for name, authorization := range cases {
		t.Run(name, func(t *testing.T) {
			queries := dbmocks.NewMockQuerier(t)
			publisher := newMTADataPathPublisher(t)
			listenerID, tenantID, poolID := uuid.New(), uuid.New(), uuid.New()
			queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
				ID: listenerID, ListenerType: "mta", StreamType: "transactional",
			}, nil).Once()
			queries.EXPECT().GetIPPoolDeliveryAuthorization(mock.Anything, db.GetIPPoolDeliveryAuthorizationParams{TenantID: tenantID, PoolID: poolID}).
				Return(authorization, nil).Once()

			sess := newDataTestSession(t, queries, acceptedRecipient{
				address: "user@example.test",
				route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
			})
			sess.evaluator = routingtest.Script(t, "mta", `local deps = { relay = { "relay-primary" }, pool = { "pool-a" } }
function handle(mail, corbie)
  return corbie.relay:smtp{ ref = "relay-primary", pool = "pool-a" }
end`, map[string]string{"pool-a": poolID.String()})
			sess.publisher = publisher

			err := sess.Data([]byte("From: sender@example.net\r\nSubject: relay\r\n"), strings.NewReader("hello"))
			var smtpErr *ravenserver.SMTPError
			require.ErrorAs(t, err, &smtpErr)
			assert.Equal(t, 451, smtpErr.Code)
			assert.Zero(t, sess.acceptedMessages)
		})
	}
}

// The task names the stored object, and nothing is left in scratch once DATA has answered.
func TestSessionDataWritesOnlyScratchAndStoresTheMessage(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	publisher := newMTADataPathPublisher(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	rawHeaders := []byte("From: sender@example.net\r\nSubject: relay\r\n")
	rawBody := "hello work root"
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
		StreamType:   "transactional",
	}, nil).Once()

	var publishedTask *events.SmtpEgressTask
	publisher.EXPECT().Publish(mock.Anything, testRelayPoolSubject, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, subject string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		assert.Equal(t, testRelayPoolSubject, subject)
		task, ok := msg.(*events.SmtpEgressTask)
		require.True(t, ok)
		publishedTask = task
		return nil
	}).Once()

	workRoot := t.TempDir()
	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { relay = { "relay-primary" } }
function handle(mail, corbie)
  return corbie.relay:smtp{ ref = "relay-primary" }
end`, nil)
	sess.publisher = publisher
	sess.scratchDir = workRoot

	err := sess.Data(rawHeaders, strings.NewReader(rawBody))
	require.NoError(t, err)
	require.NotNil(t, publishedTask)

	assert.Regexp(t, `^`+tenantID.String()+`/\d{4}-\d{2}-\d{2}/[0-9a-f-]{36}$`, publishedTask.GetPayload().GetSpoolKey())
	assertNoFiles(t, workRoot)

	rendered, readErr := storedMessage(t, sess, publishedTask.GetPayload())
	require.NoError(t, readErr)
	assert.True(t, bytes.Equal(buildRawMessage(rawHeaders, []byte(rawBody)), rendered))
}

func TestSessionDataPublishesAutoReplyTask(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	publisher := newMTADataPathPublisher(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	poolID := uuid.New()
	templateRef := "support-v1"
	statusVerified := verifiedSendingDomainStatus
	templateActive := true
	templateTextBody := "Hi {{ .sender.header.display_name }},\nWe received your message to {{ .mailbox.address }} about {{ .message.subject }}."
	templateHeaders := []byte(`[{"name":"X-Auto-Reply-Template","value":"support-v1"}]`)
	rawHeaders := []byte("From: Original Sender <original@example.net>\r\nSubject: Need help\r\nMessage-ID: <original-message@example.net>\r\n")
	rawBody := "hello world"

	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
		StreamType:   "transactional",
	}, nil).Once()
	queries.EXPECT().GetAutoReplyTemplateByRef(mock.Anything, db.GetAutoReplyTemplateByRefParams{
		TenantID:    tenantID,
		TemplateRef: templateRef,
	}).Return(db.AutoReplyTemplate{
		TenantID:    tenantID,
		TemplateRef: templateRef,
		FromAddress: "no-reply@example.test",
		Subject:     "Auto: {{ .message.subject }}",
		TextBody:    &templateTextBody,
		Headers:     templateHeaders,
		IsActive:    &templateActive,
	}, nil).Once()
	dkimVerified := true
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         &statusVerified,
		DkimVerified:   &dkimVerified,
		SendingEnabled: true,
	}, nil).Once()
	queries.EXPECT().ListIPPoolsByStreamType(mock.Anything, "system").Return([]db.ListIPPoolsByStreamTypeRow{{
		IpPool:          db.IpPool{ID: poolID, Weight: 1, StreamType: "system"},
		EffectiveWeight: 1,
	}}, nil).Once()

	var publishedTask *events.SmtpEgressTask
	publisher.EXPECT().Publish(mock.Anything, smtpEgressPoolSubjectPrefix+poolID.String(), mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, subject string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		assert.Equal(t, smtpEgressPoolSubjectPrefix+poolID.String(), subject)
		task, ok := msg.(*events.SmtpEgressTask)
		require.True(t, ok)
		publishedTask = task
		return nil
	}).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "support@example.test",
		route: db.InboundRoute{
			TenantID:      tenantID,
			MtaListenerID: listenerID,
			DomainName:    "example.test",
		},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { template = { "support-v1" } }
function handle(mail, corbie)
  return corbie.reply{ template = "support-v1" }
end`, nil)
	sess.publisher = publisher
	sess.mailFrom = "sender@example.net"

	err := sess.Data(rawHeaders, strings.NewReader(rawBody))
	require.NoError(t, err)
	require.NotNil(t, publishedTask)
	assert.Equal(t, 1, sess.acceptedMessages)
	assert.Equal(t, events.MailStreamType_MAIL_STREAM_TYPE_SYSTEM, publishedTask.GetMetadata().GetMailStreamType())
	require.NotNil(t, publishedTask.GetMetadata().GetRoutingDecision())
	assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_AUTO_REPLY, publishedTask.GetMetadata().GetRoutingDecision().GetTerminalAction())
	assert.False(t, publishedTask.GetMetadata().GetRoutingDecision().GetUsedListenerDefault(), "an explicit script terminal is not the listener default")
	assert.Equal(t, events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD, publishedTask.GetSigningPolicy())
	require.NotNil(t, publishedTask.GetDeliveryTarget())
	require.NotNil(t, publishedTask.GetDeliveryTarget().GetDirectMx())
	require.NotNil(t, publishedTask.GetPayload())
	assert.Equal(t, events.BodyType_BODY_TYPE_7BIT, publishedTask.GetPayload().GetEnvelope().GetBodyType())
	assert.False(t, publishedTask.GetPayload().GetEnvelope().GetRequiresSmtputf8())
	assert.Equal(t, "<>", publishedTask.GetPayload().GetEnvelope().GetMailFrom())
	assert.Equal(t, "example.test", publishedTask.GetStandardSigningDomain())
	require.Len(t, publishedTask.GetPayload().GetEnvelope().GetRcptTo(), 1)
	assert.Equal(t, "sender@example.net", publishedTask.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())

	_, renderedHeaders, renderedBody := renderedMTAMessageParts(t, sess, publishedTask.GetPayload())
	assert.Equal(t, "no-reply@example.test", renderedHeaders.Get("From"))
	assert.Equal(t, "sender@example.net", renderedHeaders.Get("To"))
	assert.Equal(t, "Auto: Need help", renderedHeaders.Get("Subject"))
	assert.Equal(t, "auto-replied", renderedHeaders.Get("Auto-Submitted"))
	assert.Equal(t, "support-v1", renderedHeaders.Get("X-Auto-Reply-Template"))
	assert.Equal(t, "<original-message@example.net>", renderedHeaders.Get("In-Reply-To"))
	assert.Equal(t, "<original-message@example.net>", renderedHeaders.Get("References"))
	assert.NotEmpty(t, renderedHeaders.Get("Message-ID"))
	assert.Equal(t, "Hi Original Sender,\r\nWe received your message to support@example.test about Need help.", string(renderedBody))
}

func TestSessionDataSuppressesAutoReplyForNullReversePathSender(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	templateActive := true
	templateTextBody := "Hi there"

	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
		StreamType:   "transactional",
	}, nil).Once()
	queries.EXPECT().GetAutoReplyTemplateByRef(mock.Anything, db.GetAutoReplyTemplateByRefParams{
		TenantID:    tenantID,
		TemplateRef: "support-v1",
	}).Return(db.AutoReplyTemplate{
		TenantID:    tenantID,
		TemplateRef: "support-v1",
		FromAddress: "no-reply@example.test",
		Subject:     "Auto",
		TextBody:    &templateTextBody,
		IsActive:    &templateActive,
	}, nil).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "support@example.test",
		route: db.InboundRoute{
			TenantID:      tenantID,
			MtaListenerID: listenerID,
			DomainName:    "example.test",
		},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { template = { "support-v1" } }
function handle(mail, corbie)
  return corbie.reply{ template = "support-v1" }
end`, nil)
	sess.mailFrom = "<>"

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: hello\r\n"), strings.NewReader("hello world"))
	require.NoError(t, err)
	assert.Equal(t, 1, sess.acceptedMessages)
}

func TestSessionDataSuppressesAutoReplyForAutomatedMessage(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	templateActive := true
	templateTextBody := "Hi there"

	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID: listenerID, ListenerType: "mta", StreamType: "transactional",
	}, nil).Once()
	queries.EXPECT().GetAutoReplyTemplateByRef(mock.Anything, db.GetAutoReplyTemplateByRefParams{
		TenantID: tenantID, TemplateRef: "support-v1",
	}).Return(db.AutoReplyTemplate{
		TenantID: tenantID, TemplateRef: "support-v1", FromAddress: "no-reply@example.test",
		Subject: "Auto", TextBody: &templateTextBody, IsActive: &templateActive,
	}, nil).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "support@example.test",
		route: db.InboundRoute{
			TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test",
		},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { template = { "support-v1" } }
function handle(mail, corbie)
  return corbie.reply{ template = "support-v1" }
end`, nil)
	sess.mailFrom = "sender@example.net"

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: hello\r\nAuto-Submitted: auto-generated\r\n"), strings.NewReader("hello world"))
	require.NoError(t, err)
	assert.Equal(t, 1, sess.acceptedMessages)
}

func TestSessionDataReturnsTemporaryErrorWhenSMTPRelayPublishFails(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	publisher := newMTADataPathPublisher(t)
	listenerID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
	}, nil).Once()

	var publishedTask *events.SmtpEgressTask
	publisher.EXPECT().Publish(mock.Anything, testRelayPoolSubject, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, _ string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		task, ok := msg.(*events.SmtpEgressTask)
		require.True(t, ok)
		publishedTask = task
		return errors.New("nats unavailable")
	}).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: uuid.New(), MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { relay = { "relay-primary" } }
function handle(mail, corbie)
  return corbie.relay:smtp{ ref = "relay-primary" }
end`, nil)
	sess.publisher = publisher

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: relay\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.Equal(t, "unable to queue message for relay; support_ref="+sess.transactionRef, smtpErr.Message)
	assert.Equal(t, 0, sess.acceptedMessages)
	require.NotNil(t, publishedTask)
	// The message was stored before the publish failed; it expires with the spool's maximum age.
	_, statErr := storedMessage(t, sess, publishedTask.GetPayload())
	require.NoError(t, statErr)
}

// Two recipient contexts with the same copy share one stored object, which stays stored when the
// second task's publish fails.
func TestSessionDataStoresOneObjectForIdenticalCopies(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	publisher := newMTADataPathPublisher(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
	}, nil).Twice()

	var firstTask *events.SmtpEgressTask
	var secondTask *events.SmtpEgressTask
	publisher.EXPECT().Publish(mock.Anything, testRelayPoolSubject, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, _ string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		task, ok := msg.(*events.SmtpEgressTask)
		require.True(t, ok)
		firstTask = task
		return nil
	}).Once()
	publisher.EXPECT().Publish(mock.Anything, testRelayPoolSubject, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, _ string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		task, ok := msg.(*events.SmtpEgressTask)
		require.True(t, ok)
		secondTask = task
		return errors.New("nats unavailable")
	}).Once()

	sess := newDataTestSession(
		t,
		queries,
		acceptedRecipient{
			address: "first@example.test",
			route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
		},
		acceptedRecipient{
			address: "second@example.test",
			route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
		},
	)
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { relay = { "relay-primary" } }
function handle(mail, corbie)
  return corbie.relay:smtp{ ref = "relay-primary" }
end`, nil)
	sess.publisher = publisher

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: relay\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.Equal(t, "unable to queue message for relay; support_ref="+sess.transactionRef, smtpErr.Message)
	assert.Zero(t, sess.acceptedMessages)
	require.NotNil(t, firstTask)
	require.NotNil(t, secondTask)

	assert.Equal(t, firstTask.GetPayload().GetSpoolKey(), secondTask.GetPayload().GetSpoolKey())
	assert.Equal(t, 1, storedMessageCount(t, sess))
	_, statErr := storedMessage(t, sess, secondTask.GetPayload())
	require.NoError(t, statErr)
}

func assertNoFiles(t *testing.T, root string) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			t.Errorf("unexpected file %s", path)
		}
		return err
	}))
}

func TestSessionDataPublishesS3StoreSideEffectTask(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	publisher := newMTADataPathPublisher(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	rawHeaders := []byte("From: sender@example.net\r\nSubject: archive\r\n")
	rawBody := "hello world"
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:                    listenerID,
		ListenerType:          "mta",
		StreamType:            "transactional",
		RspamdScanningEnabled: true,
	}, nil).Once()

	var publishedTask *events.S3EgressTask
	publisher.EXPECT().Publish(mock.Anything, s3EgressSubject, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, subject string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		assert.Equal(t, s3EgressSubject, subject)
		task, ok := msg.(*events.S3EgressTask)
		require.True(t, ok)
		publishedTask = task
		return nil
	}).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { storage = { "archive" } }
function handle(mail, corbie)
  corbie.archive:s3{ ref = "archive", key = "support/" .. mail.received_at.yyyy .. "/" .. mail.message.ref .. ".eml" }
end`, nil)
	sess.publisher = publisher
	sess.auth = staticAuthenticationVerifier{env: mailfacts.Auth{
		DKIM: mailfacts.DKIM{Status: "pass", AnyPass: true, AnyAlignedPass: true},
	}}

	err := sess.Data(rawHeaders, strings.NewReader(rawBody))
	require.NoError(t, err)
	require.NotNil(t, publishedTask)
	assert.Equal(t, 1, sess.acceptedMessages)
	assert.Equal(t, tenantID.String(), publishedTask.GetMetadata().GetTenantId())
	assert.Equal(t, listenerID.String(), publishedTask.GetMetadata().GetListenerId())
	require.NotNil(t, publishedTask.GetMetadata().GetRoutingDecision())
	assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_DROP, publishedTask.GetMetadata().GetRoutingDecision().GetTerminalAction())
	assert.True(t, publishedTask.GetMetadata().GetRoutingDecision().GetUsedListenerDefault(), "the script staged no terminal, so the MTA default (drop) applied")
	require.NotNil(t, publishedTask.GetDestination())
	assert.Equal(t, "archive", publishedTask.GetDestination().GetStorageRef())
	acceptedAt := time.Unix(publishedTask.GetMetadata().GetAcceptedAtUtc(), 0).UTC()
	// The script computes the key from the message ref; there is no template.
	expectedObjectKey := fmt.Sprintf("support/%04d/%s.eml", acceptedAt.Year(), publishedTask.GetMetadata().GetMessageRef())
	assert.Equal(t, expectedObjectKey, publishedTask.GetDestination().GetObjectKey())
	require.NotNil(t, publishedTask.GetPayload())
	require.Len(t, publishedTask.GetPayload().GetEnvelope().GetRcptTo(), 1)
	assert.Equal(t, "user@example.test", publishedTask.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())

	rendered, readErr := storedMessage(t, sess, publishedTask.GetPayload())
	require.NoError(t, readErr)
	assert.True(t, bytes.Equal(buildRawMessage(rawHeaders, []byte(rawBody)), rendered))
}

func TestSessionDataPrependsAuthenticationResultsToEmittedCopy(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	rawHeaders := []byte("From: sender@example.net\r\nSubject: auth header\r\n")
	rawBody := "hello world"
	rawMessage := buildRawMessage(rawHeaders, []byte(rawBody))

	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		TenantID:     tenantID,
		ListenerType: "mta",
		StreamType:   "transactional",
	}, nil).Once()

	publisher := messagingmocks.NewMockPublisher(t)
	publisher.EXPECT().Publish(mock.Anything, config.DefaultLedgerWriterSubject, mock.Anything, mock.Anything).Return(nil).Maybe()
	var publishedTask *events.S3EgressTask
	publisher.EXPECT().Publish(mock.Anything, s3EgressSubject, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, _ string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		task, ok := msg.(*events.S3EgressTask)
		require.True(t, ok)
		publishedTask = task
		return nil
	}).Once()
	var acceptanceBatch *events.MailEventBatch
	publisher.EXPECT().Publish(mock.Anything, config.DefaultLedgerWriterBatchSubject, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, _ string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		batch, ok := msg.(*events.MailEventBatch)
		require.True(t, ok)
		acceptanceBatch = proto.Clone(batch).(*events.MailEventBatch)
		return nil
	}).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { storage = { "archive" } }
function handle(mail, corbie)
  corbie.archive:s3{ ref = "archive", key = "archive/" .. mail.message.ref .. ".eml" }
end`, nil)
	sess.publisher = publisher
	sess.domain = "MX.Example.Test."
	sess.auth = staticAuthenticationVerifier{env: mailfacts.Auth{
		SPF: mailfacts.SPF{Status: "pass", Domain: "example.net", Identity: "mailfrom"},
		DKIM: mailfacts.DKIM{
			Status:         "pass",
			AnyPass:        true,
			AnyAlignedPass: true,
			Results: []mailfacts.DKIMResult{{
				Status:   "pass",
				Domain:   "example.net",
				Selector: "mx1",
				Identity: "sender@example.net",
			}},
		},
		DMARC: mailfacts.DMARC{Status: "pass", Domain: "example.net"},
		ARC:   mailfacts.ARC{Status: "none"},
	}}

	require.NoError(t, sess.Data(rawHeaders, strings.NewReader(rawBody)))
	require.NotNil(t, publishedTask)
	require.NotNil(t, acceptanceBatch)
	require.Len(t, acceptanceBatch.GetEvents(), 1)

	rendered, err := storedMessage(t, sess, publishedTask.GetPayload())
	require.NoError(t, err)
	require.True(t, bytes.HasSuffix(rendered, rawMessage))
	prefix := rendered[:len(rendered)-len(rawMessage)]
	unfolded := strings.ReplaceAll(string(prefix), "\r\n ", " ")
	assert.True(t, strings.HasPrefix(unfolded, "Authentication-Results: mx.example.test; spf=pass smtp.mailfrom=example.net"))
	assert.Contains(t, unfolded, "dkim=pass header.d=example.net header.s=mx1 header.i=sender@example.net")
	assert.Contains(t, unfolded, "dmarc=pass header.from=example.net")
	assert.Contains(t, unfolded, "arc=none")
	assert.True(t, strings.HasSuffix(string(prefix), "\r\n"))

	assert.Equal(t, int64(len(rendered)), publishedTask.GetPayload().GetSizeBytes())
	var acceptedHash [32]byte
	copy(acceptedHash[:], acceptanceBatch.GetEvents()[0].GetAcceptedEmlSha256())
	assert.Equal(t, sha256.Sum256(rendered), acceptedHash, "acceptance hash must identify the emitted copy")
	assert.NotEqual(t, sha256.Sum256(rawMessage), acceptedHash, "acceptance hash must cover the prepended header")
}

func TestSessionDataPublishesS3StoreSideEffectTaskWithObjectKeyTemplate(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	publisher := newMTADataPathPublisher(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	rawHeaders := []byte("From: Original Sender <Sender@Example.Net>\r\nSubject: VIP Support / Queue\r\nMessage-ID: <message-1@example.net>\r\n")
	rawBody := "hello world"
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:                    listenerID,
		ListenerType:          "mta",
		StreamType:            "transactional",
		RspamdScanningEnabled: true,
	}, nil).Once()

	var publishedTask *events.S3EgressTask
	publisher.EXPECT().Publish(mock.Anything, s3EgressSubject, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, subject string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		assert.Equal(t, s3EgressSubject, subject)
		task, ok := msg.(*events.S3EgressTask)
		require.True(t, ok)
		publishedTask = task
		return nil
	}).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "Support+VIP@Example.Test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "Example.Test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { storage = { "inbound-archive" } }
function handle(mail, corbie)
  local key = string.format("support/%s/%s/%s/%s.eml", mail.route.domain, mail.received_at.yyyy, mail.route.local_part, corbie.hash:sha256_hex(mail.message.message_id):sub(1, 32))
  corbie.archive:s3{ ref = "inbound-archive", key = key }
end`, nil)
	sess.publisher = publisher
	sess.auth = staticAuthenticationVerifier{env: mailfacts.Auth{
		DKIM: mailfacts.DKIM{Status: "pass", AnyPass: true, AnyAlignedPass: true},
	}}

	err := sess.Data(rawHeaders, strings.NewReader(rawBody))
	require.NoError(t, err)
	require.NotNil(t, publishedTask)
	require.NotNil(t, publishedTask.GetDestination())
	acceptedAt := time.Unix(publishedTask.GetMetadata().GetAcceptedAtUtc(), 0).UTC()
	messageIDHash := sha256.Sum256([]byte("<message-1@example.net>"))
	expectedObjectKey := fmt.Sprintf(
		"support/example.test/%04d/Support+VIP/%s.eml",
		acceptedAt.Year(),
		hex.EncodeToString(messageIDHash[:])[:32],
	)
	assert.Equal(t, expectedObjectKey, publishedTask.GetDestination().GetObjectKey())

	rendered, readErr := storedMessage(t, sess, publishedTask.GetPayload())
	require.NoError(t, readErr)
	assert.True(t, bytes.Equal(buildRawMessage(rawHeaders, []byte(rawBody)), rendered))
}

func TestSessionDataPublishesSMTPForwardSideEffectTask(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	publisher := newMTADataPathPublisher(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	poolID := uuid.New()
	rawHeaders := []byte("From: sender@example.net\r\nSubject: forward\r\n")
	rawBody := "hello world"
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		TenantID:     tenantID,
		ListenerType: "mta",
		StreamType:   "marketing",
	}, nil).Once()
	queries.EXPECT().GetVerifiedSMTPForwardDestinationByRef(mock.Anything, db.GetVerifiedSMTPForwardDestinationByRefParams{
		TenantID: tenantID, DestinationRef: "owner",
	}).Return(db.SmtpForwardDestination{TenantID: tenantID, DestinationRef: "owner", EmailAddress: "owner@example.net", VerificationStatus: "verified"}, nil).Once()
	queries.EXPECT().ListIPPoolsByStreamType(mock.Anything, "system").Return([]db.ListIPPoolsByStreamTypeRow{{
		IpPool:          db.IpPool{ID: poolID, Weight: 1, StreamType: "system"},
		EffectiveWeight: 1,
	}}, nil).Once()

	var publishedTask *events.SmtpEgressTask
	publisher.EXPECT().Publish(mock.Anything, smtpEgressPoolSubjectPrefix+poolID.String(), mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, subject string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		assert.Equal(t, smtpEgressPoolSubjectPrefix+poolID.String(), subject)
		task, ok := msg.(*events.SmtpEgressTask)
		require.True(t, ok)
		publishedTask = task
		return nil
	}).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { forward = { "owner" } }
function handle(mail, corbie)
  corbie.forward:smtp{ ref = "owner" }
end`, nil)
	sess.publisher = publisher
	sess.auth = staticAuthenticationVerifier{env: mailfacts.Auth{
		SPF: mailfacts.SPF{Status: "pass", Domain: "example.net", Identity: "mailfrom"},
		DKIM: mailfacts.DKIM{
			Status:         "pass",
			AnyPass:        true,
			AnyAlignedPass: true,
			Results: []mailfacts.DKIMResult{{
				Status:   "pass",
				Domain:   "example.net",
				Selector: "mx1",
				Identity: "sender@example.net",
			}},
		},
		DMARC: mailfacts.DMARC{Status: "pass", Domain: "example.net", Applied: true, AlignedDKIMPass: true},
		ARC:   mailfacts.ARC{Status: "fail", FailedInstance: 1},
	}}

	err := sess.Data(rawHeaders, strings.NewReader(rawBody))
	require.NoError(t, err)
	require.NotNil(t, publishedTask)
	assert.Equal(t, 1, sess.acceptedMessages)
	require.NotNil(t, publishedTask.GetMetadata().GetRoutingDecision())
	assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_DROP, publishedTask.GetMetadata().GetRoutingDecision().GetTerminalAction())
	require.NotNil(t, publishedTask.GetDeliveryTarget())
	require.NotNil(t, publishedTask.GetDeliveryTarget().GetDirectMx())
	assert.Equal(t, events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_FORWARD, publishedTask.GetSigningPolicy())
	assert.Equal(t, events.MailStreamType_MAIL_STREAM_TYPE_SYSTEM, publishedTask.GetMetadata().GetMailStreamType())
	require.NotNil(t, publishedTask.GetArcSealContext())
	assert.Equal(t, events.ArcChainValidationStatus_ARC_CHAIN_VALIDATION_STATUS_FAIL, publishedTask.GetArcSealContext().GetChainValidation())
	assert.Contains(t, publishedTask.GetArcSealContext().GetAuthenticationResults(), "spf=pass smtp.mailfrom=example.net")
	assert.Contains(t, publishedTask.GetArcSealContext().GetAuthenticationResults(), "dkim=pass header.d=example.net header.s=mx1 header.i=sender@example.net")
	assert.Contains(t, publishedTask.GetArcSealContext().GetAuthenticationResults(), "dmarc=pass header.from=example.net")
	assert.Contains(t, publishedTask.GetArcSealContext().GetAuthenticationResults(), "arc=fail")
	require.NotNil(t, publishedTask.GetInboundFailureContext())
	assert.True(t, publishedTask.GetInboundFailureContext().GetExternalDsnAllowed())
	assert.Equal(t, events.InboundDsnAuthorization_INBOUND_DSN_AUTHORIZATION_SPF_MAILFROM, publishedTask.GetInboundFailureContext().GetAuthorization())
	assert.Equal(t, "sender@example.net", publishedTask.GetInboundFailureContext().GetOriginalMailFrom())
	require.NotNil(t, publishedTask.GetPayload())
	require.Len(t, publishedTask.GetPayload().GetEnvelope().GetRcptTo(), 1)
	assert.Equal(t, "owner@example.net", publishedTask.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())

	rendered, readErr := storedMessage(t, sess, publishedTask.GetPayload())
	require.NoError(t, readErr)
	assert.True(t, bytes.Equal(buildRawMessage(rawHeaders, []byte(rawBody)), rendered))
}

func TestSessionDataPublishesSMTPRelayAfterSMTPForwardToOriginalRecipient(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	publisher := newMTADataPathPublisher(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	poolID := uuid.New()
	rawHeaders := []byte("From: sender@example.net\r\nSubject: forward relay\r\n")
	rawBody := "hello world"
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		TenantID:     tenantID,
		ListenerType: "mta",
		StreamType:   "transactional",
	}, nil).Once()
	queries.EXPECT().GetVerifiedSMTPForwardDestinationByRef(mock.Anything, db.GetVerifiedSMTPForwardDestinationByRefParams{
		TenantID: tenantID, DestinationRef: "owner",
	}).Return(db.SmtpForwardDestination{TenantID: tenantID, DestinationRef: "owner", EmailAddress: "owner@example.net", VerificationStatus: "verified"}, nil).Once()
	queries.EXPECT().ListIPPoolsByStreamType(mock.Anything, "system").Return([]db.ListIPPoolsByStreamTypeRow{{
		IpPool:          db.IpPool{ID: poolID, Weight: 1, StreamType: "system"},
		EffectiveWeight: 1,
	}}, nil).Once()

	var publishedForwardTask *events.SmtpEgressTask
	var publishedRelayTask *events.SmtpEgressTask
	publisher.EXPECT().Publish(mock.Anything, smtpEgressPoolSubjectPrefix+poolID.String(), mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, subject string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		assert.Equal(t, smtpEgressPoolSubjectPrefix+poolID.String(), subject)
		task, ok := msg.(*events.SmtpEgressTask)
		require.True(t, ok)
		publishedForwardTask = task
		return nil
	}).Once()
	publisher.EXPECT().Publish(mock.Anything, testRelayPoolSubject, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, subject string, msg protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
		assert.Equal(t, testRelayPoolSubject, subject)
		task, ok := msg.(*events.SmtpEgressTask)
		require.True(t, ok)
		publishedRelayTask = task
		return nil
	}).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { forward = { "owner" }, relay = { "relay-primary" } }
function handle(mail, corbie)
  corbie.forward:smtp{ ref = "owner" }
  return corbie.relay:smtp{ ref = "relay-primary" }
end`, nil)
	sess.publisher = publisher
	sess.domain = "mx.example.test"
	sess.auth = staticAuthenticationVerifier{env: mailfacts.Auth{
		DKIM: mailfacts.DKIM{Status: "pass", AnyPass: true, AnyAlignedPass: true},
	}}

	err := sess.Data(rawHeaders, strings.NewReader(rawBody))
	require.NoError(t, err)
	require.NotNil(t, publishedForwardTask)
	require.NotNil(t, publishedRelayTask)
	assert.Equal(t, events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY, publishedForwardTask.GetMetadata().GetRoutingDecision().GetTerminalAction())
	assert.NotEmpty(t, publishedForwardTask.GetMetadata().GetRoutingDecision().GetScriptRevisionId())
	assert.Equal(t, events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_FORWARD, publishedForwardTask.GetSigningPolicy())
	require.NotNil(t, publishedForwardTask.GetArcSealContext())
	require.Len(t, publishedForwardTask.GetPayload().GetEnvelope().GetRcptTo(), 1)
	assert.Equal(t, "owner@example.net", publishedForwardTask.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())
	assert.Equal(t, events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_FORWARD, publishedRelayTask.GetSigningPolicy())
	require.NotNil(t, publishedRelayTask.GetArcSealContext())
	// A forward is a copy: the relay terminal still delivers to the original
	// recipient, unlike the legacy rule chain that rewrote the envelope.
	require.Len(t, publishedRelayTask.GetPayload().GetEnvelope().GetRcptTo(), 1)
	assert.Equal(t, "user@example.test", publishedRelayTask.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())
	require.NotNil(t, publishedRelayTask.GetDeliveryTarget().GetSmarthostRelay())
	assert.Equal(t, "relay-primary", publishedRelayTask.GetDeliveryTarget().GetSmarthostRelay().GetRelayRef())
	assert.Equal(t, 1, sess.acceptedMessages)

	forwardRendered, readErr := storedMessage(t, sess, publishedForwardTask.GetPayload())
	require.NoError(t, readErr)
	assert.True(t, bytes.HasSuffix(forwardRendered, buildRawMessage(rawHeaders, []byte(rawBody))))
	assert.True(t, strings.HasPrefix(string(forwardRendered), "Authentication-Results: mx.example.test;"))

	rendered, readErr := storedMessage(t, sess, publishedRelayTask.GetPayload())
	require.NoError(t, readErr)
	assert.True(t, bytes.HasSuffix(rendered, buildRawMessage(rawHeaders, []byte(rawBody))))
	assert.True(t, strings.HasPrefix(string(rendered), "Authentication-Results: mx.example.test;"))
}

func TestSessionDataDiscardsSideEffectsWhenSingleContextRejects(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	publisher := newMTADataPathPublisher(t)
	listenerID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		ListenerType: "mta",
	}, nil).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: uuid.New(), MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `local deps = { storage = { "archive" } }
function handle(mail, corbie)
  corbie.archive:s3{ ref = "archive", key = "a/" .. mail.message.ref .. ".eml" }
  return corbie.reject{ text = "blocked" }
end`, nil)
	sess.publisher = publisher

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: blocked webhook\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, "blocked", smtpErr.Message)
	assert.Equal(t, 0, sess.acceptedMessages)
}

func TestSessionDataEvaluatesAuthenticationContext(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:                    listenerID,
		ListenerType:          "mta",
		RspamdScanningEnabled: true,
	}, nil).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: uuid.New(), MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `function handle(mail, corbie)
  if mail.auth.spf.status == "pass" and mail.auth.dkim.any_pass and mail.auth.dmarc.status == "pass" and mail.auth.arc.status == "fail" then
    return corbie.reject{ text = "blocked by auth results" }
  end
end`, nil)
	sess.auth = staticAuthenticationVerifier{env: mailfacts.Auth{
		SPF:   mailfacts.SPF{Status: "pass", Domain: "example.net", Identity: "mailfrom"},
		DKIM:  mailfacts.DKIM{Status: "pass", AnyPass: true},
		DMARC: mailfacts.DMARC{Status: "pass", Applied: true, AlignedDKIMPass: true},
		ARC:   mailfacts.ARC{Status: "fail", FailedInstance: 1},
	}}

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: auth\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, "blocked by auth results", smtpErr.Message)
}

func TestSessionDataEvaluatesVerdictContext(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:                    listenerID,
		ListenerType:          "mta",
		RspamdScanningEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetTenantFeature(mock.Anything, db.GetTenantFeatureParams{TenantID: tenantID, Feature: "inbound_spam_scan"}).Return(true, nil).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `function handle(mail, corbie)
  if mail.verdicts.is_spam and mail.verdicts.has_malware and mail.verdicts.malware_names[1] == "Eicar-Signature" and mail.verdicts.action == "reject" then
    return corbie.reject{ text = "blocked by verdicts" }
  end
end`, nil)
	sess.verdicts = staticVerdictScanner{env: mailfacts.Verdicts{
		Action:        "reject",
		Score:         15,
		RequiredScore: 10,
		IsSpam:        true,
		HasMalware:    true,
		MalwareNames:  []string{"Eicar-Signature"},
	}}

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: verdicts\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, "blocked by verdicts", smtpErr.Message)
}

func TestSessionDataIntegratesRspamdVerdictScan(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	rawHeaders := []byte("From: sender@example.net\r\nSubject: verdict integration\r\n")
	rawBody := "hello world"

	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:                    listenerID,
		ListenerType:          "mta",
		RspamdScanningEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetTenantFeature(mock.Anything, db.GetTenantFeatureParams{TenantID: tenantID, Feature: "inbound_spam_scan"}).Return(true, nil).Once()

	var capturedBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/checkv2", r.URL.Path)
		assert.Equal(t, "message/rfc822", r.Header.Get("Content-Type"))
		assert.Equal(t, tenantID.String()+":"+listenerID.String(), r.Header.Get("User"))
		assert.Equal(t, "sender@example.net", r.Header.Get("From"))
		assert.Equal(t, "user@example.test", r.Header.Get("Rcpt"))
		assert.Equal(t, "queue-123", r.Header.Get("Queue-Id"))
		assert.Empty(t, r.Header.Get("IP"))
		assert.Empty(t, r.Header.Get("Helo"))

		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		capturedBody = body

		w.Header().Set("Content-Type", "application/json")
		_, err = w.Write([]byte(`{
			"is_skipped": false,
			"score": 15,
			"required_score": 10,
			"action": "reject",
			"symbols": {
				"CLAM_VIRUS": {
					"name": "CLAM_VIRUS",
					"score": 0,
					"metric_score": 0,
					"options": ["Eicar-Signature"]
				}
			}
		}`))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `function handle(mail, corbie)
  if mail.verdicts.action == "reject" and mail.verdicts.is_spam and mail.verdicts.has_malware and mail.verdicts.malware_names[1] == "Eicar-Signature" then
    return corbie.reject{ text = "blocked by rspamd integration" }
  end
end`, nil)
	sess.sessionID = "queue-123"
	client, clientErr := rspamd.New(rspamd.Config{Addr: server.URL})
	require.NoError(t, clientErr)
	sess.verdicts = newVerdictScanner(client)

	err := sess.Data(rawHeaders, strings.NewReader(rawBody))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, "blocked by rspamd integration", smtpErr.Message)
	assert.True(t, bytes.Equal(buildRawMessage(rawHeaders, []byte(rawBody)), capturedBody))
}

func TestSessionDataExposesRspamdScanErrorInVerdicts(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	tenantID := uuid.New()

	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:                    listenerID,
		ListenerType:          "mta",
		RspamdScanningEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetTenantFeature(mock.Anything, db.GetTenantFeatureParams{TenantID: tenantID, Feature: "inbound_spam_scan"}).Return(true, nil).Once()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "backend unavailable", http.StatusBadGateway)
	}))
	t.Cleanup(server.Close)

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `function handle(mail, corbie)
  if mail.verdicts.error ~= "" then
    return corbie.reject{ text = "rspamd unavailable" }
  end
end`, nil)
	client, clientErr := rspamd.New(rspamd.Config{Addr: server.URL})
	require.NoError(t, clientErr)
	sess.verdicts = newVerdictScanner(client)

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: verdict error\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, "rspamd unavailable", smtpErr.Message)
}

func TestSessionDataIntegratesRspamdVerdictScanPerRecipientContext(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	allowedListenerID := uuid.New()
	blockedListenerID := uuid.New()
	allowedTenantID := uuid.New()
	blockedTenantID := uuid.New()
	rawHeaders := []byte("From: sender@example.net\r\nSubject: multi recipient verdicts\r\n")
	rawBody := "hello world"

	queries.EXPECT().GetListener(mock.Anything, allowedListenerID).Return(db.Listener{
		ID:                    allowedListenerID,
		ListenerType:          "mta",
		StreamType:            "transactional",
		RspamdScanningEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetListener(mock.Anything, blockedListenerID).Return(db.Listener{
		ID:                    blockedListenerID,
		ListenerType:          "mta",
		StreamType:            "transactional",
		RspamdScanningEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetTenantFeature(mock.Anything, db.GetTenantFeatureParams{TenantID: allowedTenantID, Feature: "inbound_spam_scan"}).Return(true, nil).Once()
	queries.EXPECT().GetTenantFeature(mock.Anything, db.GetTenantFeatureParams{TenantID: blockedTenantID, Feature: "inbound_spam_scan"}).Return(true, nil).Once()

	type capturedScanRequest struct {
		user        string
		rcpt        string
		from        string
		queueID     string
		contentType string
		path        string
		body        []byte
	}

	var (
		mu       sync.Mutex
		requests []capturedScanRequest
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)

		mu.Lock()
		requests = append(requests, capturedScanRequest{
			user:        r.Header.Get("User"),
			rcpt:        r.Header.Get("Rcpt"),
			from:        r.Header.Get("From"),
			queueID:     r.Header.Get("Queue-Id"),
			contentType: r.Header.Get("Content-Type"),
			path:        r.URL.Path,
			body:        body,
		})
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Rcpt") == "blocked@example.test" {
			_, err = w.Write([]byte(`{
				"is_skipped": false,
				"score": 15,
				"required_score": 10,
				"action": "reject",
				"symbols": {
					"CLAM_VIRUS": {
						"name": "CLAM_VIRUS",
						"score": 0,
						"metric_score": 0,
						"options": ["Eicar-Signature"]
					}
				}
			}`))
			require.NoError(t, err)
			return
		}

		_, err = w.Write([]byte(`{
			"is_skipped": false,
			"score": 0,
			"required_score": 10,
			"action": "no action",
			"symbols": {}
		}`))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	sess := newDataTestSession(
		t,
		queries,
		acceptedRecipient{
			address: "allowed@example.test",
			route: db.InboundRoute{
				TenantID:      allowedTenantID,
				MtaListenerID: allowedListenerID,
				DomainName:    "example.test",
			},
		},
		acceptedRecipient{
			address: "blocked@example.test",
			route: db.InboundRoute{
				TenantID:      blockedTenantID,
				MtaListenerID: blockedListenerID,
				DomainName:    "example.test",
			},
		},
	)
	sess.evaluator = routingtest.Script(t, "mta", `function handle(mail, corbie)
  if mail.verdicts.action == "reject" then
    return corbie.reject{ text = "blocked by rspamd integration" }
  end
end`, nil)
	sess.sessionID = "queue-456"
	client, clientErr := rspamd.New(rspamd.Config{Addr: server.URL})
	require.NoError(t, clientErr)
	sess.verdicts = newVerdictScanner(client)

	err := sess.Data(rawHeaders, strings.NewReader(rawBody))
	require.NoError(t, err)
	assert.Equal(t, 1, sess.acceptedMessages)

	expectedBody := buildRawMessage(rawHeaders, []byte(rawBody))
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, requests, 2)

	requestsByRecipient := map[string]capturedScanRequest{}
	for _, request := range requests {
		requestsByRecipient[request.rcpt] = request
	}

	allowedRequest, ok := requestsByRecipient["allowed@example.test"]
	require.True(t, ok)
	assert.Equal(t, allowedTenantID.String()+":"+allowedListenerID.String(), allowedRequest.user)
	assert.Equal(t, "sender@example.net", allowedRequest.from)
	assert.Equal(t, "queue-456", allowedRequest.queueID)
	assert.Equal(t, "message/rfc822", allowedRequest.contentType)
	assert.Equal(t, "/checkv2", allowedRequest.path)
	assert.True(t, bytes.Equal(expectedBody, allowedRequest.body))

	blockedRequest, ok := requestsByRecipient["blocked@example.test"]
	require.True(t, ok)
	assert.Equal(t, blockedTenantID.String()+":"+blockedListenerID.String(), blockedRequest.user)
	assert.Equal(t, "sender@example.net", blockedRequest.from)
	assert.Equal(t, "queue-456", blockedRequest.queueID)
	assert.Equal(t, "message/rfc822", blockedRequest.contentType)
	assert.Equal(t, "/checkv2", blockedRequest.path)
	assert.True(t, bytes.Equal(expectedBody, blockedRequest.body))
}

func TestSessionDataSkipsRspamdWithoutEntitlement(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:                    listenerID,
		ListenerType:          "mta",
		RspamdScanningEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetTenantFeature(mock.Anything, db.GetTenantFeatureParams{TenantID: tenantID, Feature: "inbound_spam_scan"}).Return(false, nil).Once()

	scanner := &countingVerdictScanner{}
	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `function handle(mail, corbie)
  if mail.verdicts.is_skipped and mail.verdicts.error == "" then
    return corbie.reject{ text = "rspamd skipped" }
  end
end`, nil)
	sess.verdicts = scanner

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: skipped\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, "rspamd skipped", smtpErr.Message)
	assert.Equal(t, 0, scanner.calls)
}

func TestSessionDataSkipsRspamdWhenListenerDisablesScanning(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:                    listenerID,
		ListenerType:          "mta",
		RspamdScanningEnabled: false,
	}, nil).Once()

	scanner := &countingVerdictScanner{}
	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.evaluator = routingtest.Script(t, "mta", `function handle(mail, corbie)
  if mail.verdicts.is_skipped and mail.verdicts.error == "" then
    return corbie.reject{ text = "rspamd skipped by listener" }
  end
end`, nil)
	sess.verdicts = scanner

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: skipped\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, "rspamd skipped by listener", smtpErr.Message)
	assert.Equal(t, 0, scanner.calls)
}

func TestSessionDataTemporarilyRejectsRspamdEntitlementLookupFailure(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:                    listenerID,
		ListenerType:          "mta",
		RspamdScanningEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetTenantFeature(mock.Anything, db.GetTenantFeatureParams{TenantID: tenantID, Feature: "inbound_spam_scan"}).Return(false, errors.New("database unavailable")).Once()

	scanner := &countingVerdictScanner{}
	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	sess.verdicts = scanner

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: lookup failure\r\n"), strings.NewReader("hello world"))
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.Equal(t, 0, scanner.calls)
}

func newDataTestSession(tb testing.TB, routes inboundRouteResolver, recipients ...acceptedRecipient) *session {
	tb.Helper()
	if queries, ok := routes.(*dbmocks.MockQuerier); ok {
		queries.EXPECT().UpsertMTARecipientOutcome(mock.Anything, mock.Anything).Return(db.MtaRecipientOutcome{}, nil).Maybe()
		queries.EXPECT().InsertSRSReturnReceiptAndOutbox(mock.Anything, mock.Anything).Return(true, nil).Maybe()
	}

	sess := &session{
		logger:             slog.New(slog.DiscardHandler),
		tracer:             otel.Tracer("smtp-mta-test"),
		ctx:                context.Background(),
		sessionID:          uuid.New().String(),
		scratchDir:         tb.TempDir(),
		routes:             routes,
		publisher:          newMTADataPathPublisher(tb),
		evaluator:          routingtest.Default{},
		feedback:           config.ResolveSMTPFeedbackIngress(config.SMTPFeedback{}),
		bodyType:           ravenserver.Body7Bit,
		mailFrom:           "sender@example.net",
		acceptedRecipients: append([]acceptedRecipient(nil), recipients...),
	}
	useTestAcceptor(sess)
	return sess
}

func renderedMTAMessageParts(tb testing.TB, sess *session, payload *events.Payload) ([]byte, mail.Headers, []byte) {
	tb.Helper()
	rendered, err := storedMessage(tb, sess, payload)
	require.NoError(tb, err)

	headerBlock, body, ok := bytes.Cut(rendered, []byte("\r\n\r\n"))
	require.True(tb, ok)
	headers := mail.ParseHeaders(headerBlock)
	require.NoError(tb, headers.Validate())
	return rendered, headers, append([]byte(nil), body...)
}

type staticAuthenticationVerifier struct {
	env mailfacts.Auth
}

type staticVerdictScanner struct {
	env mailfacts.Verdicts
}

type countingVerdictScanner struct {
	calls int
}

func (v staticAuthenticationVerifier) Verify(context.Context, authenticationVerifierInput, mail.Headers, rawMessageSource) mailfacts.Auth {
	return v.env
}

func (v staticVerdictScanner) Scan(context.Context, rawMessageSource, rspamd.ScanRequest) (mailfacts.Verdicts, error) {
	return v.env, nil
}

func (v *countingVerdictScanner) Scan(context.Context, rawMessageSource, rspamd.ScanRequest) (mailfacts.Verdicts, error) {
	v.calls++
	return mailfacts.Verdicts{}, nil
}

type recordingVerdictScanner struct {
	requests []rspamd.ScanRequest
}

func (v *recordingVerdictScanner) Scan(_ context.Context, _ rawMessageSource, req rspamd.ScanRequest) (mailfacts.Verdicts, error) {
	v.requests = append(v.requests, req)
	return mailfacts.Verdicts{Action: "no action"}, nil
}

// Recipients on one listener share its verdict, so the message is scanned
// once per listener, and the scan is billed as one scan unit on that
// listener's acceptance ledger event rather than through a DATA-path write.
func TestSessionDataScansOncePerListenerAndBillsTheAcceptanceEvent(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	scannedListenerID := uuid.New()
	unscannedListenerID := uuid.New()
	tenantID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, scannedListenerID).Return(db.Listener{
		ID: scannedListenerID, ListenerType: "mta", StreamType: "transactional", RspamdScanningEnabled: true,
	}, nil).Times(2)
	queries.EXPECT().GetListener(mock.Anything, unscannedListenerID).Return(db.Listener{
		ID: unscannedListenerID, ListenerType: "mta", StreamType: "transactional",
	}, nil).Once()
	queries.EXPECT().GetTenantFeature(mock.Anything, db.GetTenantFeatureParams{TenantID: tenantID, Feature: "inbound_spam_scan"}).Return(true, nil).Once()

	route := func(listenerID uuid.UUID) db.InboundRoute {
		return db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"}
	}
	sess := newDataTestSession(t, queries,
		acceptedRecipient{address: "a@example.test", route: route(scannedListenerID)},
		acceptedRecipient{address: "other@example.test", route: route(unscannedListenerID)},
		acceptedRecipient{address: "b@example.test", route: route(scannedListenerID)},
	)
	scanner := &recordingVerdictScanner{}
	sess.verdicts = scanner
	var acceptanceBatch *events.MailEventBatch
	publisher := messagingmocks.NewMockPublisher(t)
	publisher.EXPECT().Publish(mock.Anything, config.DefaultLedgerWriterBatchSubject, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, message protoreflect.ProtoMessage, _ ...messaging.PublishOption) error {
			acceptanceBatch = proto.Clone(message.(*events.MailEventBatch)).(*events.MailEventBatch)
			return nil
		}).Once()
	sess.publisher = publisher

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: hello\r\n"), strings.NewReader("hello world"))
	require.NoError(t, err)

	require.Len(t, scanner.requests, 1, "one scan per listener, not per recipient")
	assert.Equal(t, []string{"a@example.test", "b@example.test"}, scanner.requests[0].Rcpt)
	assert.Equal(t, tenantID.String()+":"+scannedListenerID.String(), scanner.requests[0].User)

	require.NotNil(t, acceptanceBatch)
	usage := map[string]uint64{}
	for _, event := range acceptanceBatch.GetEvents() {
		usage[event.GetListenerId()] = event.GetUsageUnits()
		if event.GetListenerId() == scannedListenerID.String() {
			assert.Equal(t, "rspamd.scan_unit", event.GetUsageMetric())
		} else {
			assert.Empty(t, event.GetUsageMetric())
		}
	}
	assert.Equal(t, map[string]uint64{scannedListenerID.String(): 1, unscannedListenerID.String(): 0}, usage)
}

// barrierVerdictScanner reports each scan's start and then holds it until
// release is closed, so a test can prove scans overlap other work.
type barrierVerdictScanner struct {
	started chan struct{}
	release chan struct{}
}

func (v *barrierVerdictScanner) Scan(ctx context.Context, _ rawMessageSource, _ rspamd.ScanRequest) (mailfacts.Verdicts, error) {
	v.started <- struct{}{}
	select {
	case <-v.release:
	case <-ctx.Done():
		return mailfacts.Verdicts{Error: ctx.Err().Error()}, ctx.Err()
	}
	return mailfacts.Verdicts{Action: "no action"}, nil
}

// waitingAuthenticationVerifier only finishes once a scan is in flight; it
// times out (and the test fails) when authentication runs before scanning.
type waitingAuthenticationVerifier struct {
	scanner    *barrierVerdictScanner
	overlapped bool
}

func (v *waitingAuthenticationVerifier) Verify(context.Context, authenticationVerifierInput, mail.Headers, rawMessageSource) mailfacts.Auth {
	select {
	case <-v.scanner.started:
		v.overlapped = true
	case <-time.After(5 * time.Second):
	}
	close(v.scanner.release)
	return mailfacts.Auth{}
}

func TestSessionDataRunsAuthenticationAlongsideVerdictScans(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	tenantID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID: listenerID, ListenerType: "mta", StreamType: "transactional", RspamdScanningEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetTenantFeature(mock.Anything, db.GetTenantFeatureParams{TenantID: tenantID, Feature: "inbound_spam_scan"}).Return(true, nil).Once()

	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test"},
	})
	scanner := &barrierVerdictScanner{started: make(chan struct{}, 1), release: make(chan struct{})}
	auth := &waitingAuthenticationVerifier{scanner: scanner}
	sess.verdicts = scanner
	sess.auth = auth

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: overlap\r\n"), strings.NewReader("hello world"))
	require.NoError(t, err)
	assert.True(t, auth.overlapped, "the verdict scan must be in flight while authentication runs")
}

func TestStartRecipientScansScansListenersConcurrently(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	tenantID := uuid.New()
	first, second := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{first, second} {
		queries.EXPECT().GetListener(mock.Anything, id).Return(db.Listener{
			ID: id, ListenerType: "mta", StreamType: "transactional", RspamdScanningEnabled: true,
		}, nil).Once()
	}
	queries.EXPECT().GetTenantFeature(mock.Anything, db.GetTenantFeatureParams{TenantID: tenantID, Feature: "inbound_spam_scan"}).Return(true, nil).Times(2)

	sess := newDataTestSession(t, queries,
		acceptedRecipient{address: "a@example.test", route: db.InboundRoute{TenantID: tenantID, MtaListenerID: first, DomainName: "example.test"}},
		acceptedRecipient{address: "b@example.test", route: db.InboundRoute{TenantID: tenantID, MtaListenerID: second, DomainName: "example.test"}},
	)
	scanner := &barrierVerdictScanner{started: make(chan struct{}, 2), release: make(chan struct{})}
	sess.verdicts = scanner

	scans, err := sess.startRecipientScans(context.Background(), fileMessageSource{})
	require.NoError(t, err)
	defer scans.stop()
	for range 2 {
		select {
		case <-scanner.started:
		case <-time.After(5 * time.Second):
			t.Fatal("both listener scans must be in flight at once")
		}
	}
	close(scanner.release)
	require.NoError(t, scans.wait())
	for _, p := range scans.pending {
		assert.True(t, p.scan.countsUsage)
	}
}

func TestSessionDataUsesPrefetchedSPF(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	listenerID := uuid.New()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID: listenerID, ListenerType: "mta", StreamType: "transactional",
	}, nil).Once()
	sess := newDataTestSession(t, queries, acceptedRecipient{
		address: "user@example.test",
		route:   db.InboundRoute{TenantID: uuid.New(), MtaListenerID: listenerID, DomainName: "example.test"},
	})
	verifier := &recordingSPFVerifier{started: make(chan context.Context, 1), release: make(chan struct{})}
	close(verifier.release)
	sess.auth = verifier
	sess.startSPFPrefetch()

	err := sess.Data([]byte("From: sender@example.net\r\nSubject: spf\r\n"), strings.NewReader("hello world"))
	require.NoError(t, err)
	require.Len(t, verifier.verifySPFs, 1)
	require.NotNil(t, verifier.verifySPFs[0], "DATA must hand the prefetched SPF result to Verify")
	assert.Equal(t, spf.StatusPass, verifier.verifySPFs[0].received.Result)
	assert.Equal(t, int32(1), verifier.spfChecks.Load())
}
