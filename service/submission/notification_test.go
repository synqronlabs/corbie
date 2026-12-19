// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	mailnotify "corbie.sh/notify"
	"corbie.sh/routing/runtime/routingtest"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
	"corbie.sh/store/spool"
)

type notificationRecorder struct {
	calls     int
	subject   string
	body      []byte
	onPublish func(body []byte)
}

func (r *notificationRecorder) PublishBytes(_ context.Context, subject string, body []byte, _ ...messaging.PublishOption) error {
	r.calls++
	r.subject = subject
	r.body = append([]byte(nil), body...)
	if r.onPublish != nil {
		r.onPublish(r.body)
	}
	return nil
}

func TestExcludeSuppressedRemovesTheTaskFromNotificationsAndCounts(t *testing.T) {
	first := &events.SmtpEgressTask{Metadata: &events.EgressMetadata{TaskId: "task-1"}}
	second := &events.SmtpEgressTask{Metadata: &events.EgressMetadata{TaskId: "task-2"}}
	run := &submissionRun{
		egressTasks:       2,
		notificationTasks: []*events.SmtpEgressTask{first, second},
		recipientHeaders:  map[string]string{"task-1": "first", "task-2": "second"},
	}

	run.excludeSuppressed([]accept.Suppressed{{TaskID: "task-1"}})

	require.Equal(t, []*events.SmtpEgressTask{second}, run.notificationTasks)
	require.Equal(t, map[string]string{"task-2": "second"}, run.recipientHeaders)
	require.Equal(t, 1, run.egressTasks)
}

func TestSubmissionAcceptanceNotificationHasNoRawEmailAndHonorsSetting(t *testing.T) {
	root := t.TempDir()
	message := "From: sender@example.test\r\nTo: recipient@example.test\r\nSubject: outbound\r\n\r\nbody\r\n"
	spoolPath := filepath.Join(root, "message.eml")
	require.NoError(t, os.WriteFile(spoolPath, []byte(message), 0o600))
	digest := sha256.Sum256([]byte(message))
	copied := &scratchCopy{root: root, path: spoolPath, object: spool.Object{Key: "tenants/t/messages/m", Size: int64(len(message))}}
	tenantID, listenerID := uuid.New().String(), uuid.New().String()
	acceptedAt := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	task := &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{
			TaskId: "submission-task-1", TenantId: tenantID, ListenerId: listenerID,
			AcceptedAtUtc:   acceptedAt.Unix(),
			RoutingDecision: &events.RoutingDecision{TerminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER},
		},
		Payload: &events.Payload{
			SpoolKey: "tenants/t/messages/m", SizeBytes: int64(len(message)), Sha256: digest[:],
			Envelope: &events.Envelope{MailFrom: "sender@example.test", RcptTo: []*events.Recipient{{Address: "recipient@example.test"}}},
		},
	}
	builder, err := mailnotify.BuilderFromConfig(config.MailNotify{
		RawMessageBaseURL: "https://raw.example.test", TokenIssuer: "corbie-test", TokenAudience: "raw-message-test",
		TokenTTLSeconds: int((25 * time.Hour).Seconds()),
		Signing:         config.HMACKeyRing{ActiveKID: "key-1", Keys: []config.HMACKey{{KID: "key-1", Secret: "test-signing-key-with-enough-bytes-for-hmac"}}},
	})
	require.NoError(t, err)

	transport := &notificationRecorder{}
	publisher, err := mailnotify.NewPublisher(transport, func(context.Context, string, string) (bool, error) { return true, nil })
	require.NoError(t, err)
	sess := &session{logger: slog.New(slog.DiscardHandler), from: "sender@example.test", notifications: mailnotify.ProducerOptions{Builder: builder, Publisher: publisher}}
	sess.publishAcceptanceNotifications(context.Background(), copied, []*events.SmtpEgressTask{task}, nil, acceptedAt)
	require.Equal(t, 1, transport.calls)
	require.Equal(t, mailnotify.EventSubject(tenantID, listenerID, mailnotify.KindAccepted), transport.subject)

	var submissionPayload mailnotify.RequestPayload
	require.NoError(t, json.Unmarshal(transport.body, &submissionPayload))
	require.Empty(t, submissionPayload.RawEmail)
	headers, err := copied.headers("")
	require.NoError(t, err)
	expected, err := builder.BuildStoredAcceptancePayload(&events.AcceptedMessage{Metadata: task.GetMetadata(), Payload: task.GetPayload()}, headers, 1, acceptedAt, false)
	require.NoError(t, err)
	require.Equal(t, expected, transport.body)

	disabledTransport := &notificationRecorder{}
	disabledPublisher, err := mailnotify.NewPublisher(disabledTransport, func(context.Context, string, string) (bool, error) { return false, nil })
	require.NoError(t, err)
	sess.notifications.Publisher = disabledPublisher
	sess.publishAcceptanceNotifications(context.Background(), copied, []*events.SmtpEgressTask{task}, nil, acceptedAt)
	require.Zero(t, disabledTransport.calls)
}

// The accept path points a task's reverse path at its feedback bounce address before the accepted
// event is built. The event still reports the client's MAIL FROM, with the rewritten address in
// return_path; a task the accept path did not rewrite has no return_path.
func TestSubmissionAcceptanceNotificationReportsOriginalSenderAndReturnPath(t *testing.T) {
	root := t.TempDir()
	message := "From: sender@example.test\r\nTo: recipient@example.test\r\nSubject: outbound\r\n\r\nbody\r\n"
	spoolPath := filepath.Join(root, "message.eml")
	require.NoError(t, os.WriteFile(spoolPath, []byte(message), 0o600))
	digest := sha256.Sum256([]byte(message))
	copied := &scratchCopy{root: root, path: spoolPath, object: spool.Object{Key: "tenants/t/messages/m", Size: int64(len(message))}}
	tenantID, listenerID := uuid.New().String(), uuid.New().String()
	acceptedAt := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	newTask := func(taskID, mailFrom string) *events.SmtpEgressTask {
		return &events.SmtpEgressTask{
			Metadata: &events.EgressMetadata{
				TaskId: taskID, TenantId: tenantID, ListenerId: listenerID, AcceptedAtUtc: acceptedAt.Unix(),
				RoutingDecision: &events.RoutingDecision{TerminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER},
			},
			Payload: &events.Payload{
				SpoolKey: "tenants/t/messages/m", SizeBytes: int64(len(message)), Sha256: digest[:],
				Envelope: &events.Envelope{MailFrom: mailFrom, RcptTo: []*events.Recipient{{Address: "recipient@example.test"}}},
			},
		}
	}
	const bounceAddress = "b+token@bounces.example.test"
	rewritten := newTask("submission-task-rewritten", bounceAddress)
	unchanged := newTask("submission-task-unchanged", "sender@example.test")
	builder, err := mailnotify.BuilderFromConfig(config.MailNotify{
		RawMessageBaseURL: "https://raw.example.test", TokenIssuer: "corbie-test", TokenAudience: "raw-message-test",
		TokenTTLSeconds: int((25 * time.Hour).Seconds()),
		Signing:         config.HMACKeyRing{ActiveKID: "key-1", Keys: []config.HMACKey{{KID: "key-1", Secret: "test-signing-key-with-enough-bytes-for-hmac"}}},
	})
	require.NoError(t, err)
	var bodies [][]byte
	transport := &notificationRecorder{onPublish: func(body []byte) { bodies = append(bodies, body) }}
	publisher, err := mailnotify.NewPublisher(transport, func(context.Context, string, string) (bool, error) { return true, nil })
	require.NoError(t, err)
	sess := &session{
		logger: slog.New(slog.DiscardHandler), from: "sender@example.test",
		notifications: mailnotify.ProducerOptions{Builder: builder, Publisher: publisher},
	}

	sess.publishAcceptanceNotifications(context.Background(), copied, []*events.SmtpEgressTask{rewritten, unchanged}, nil, acceptedAt)

	require.Len(t, bodies, 2)
	var first, second map[string]any
	require.NoError(t, json.Unmarshal(bodies[0], &first))
	require.NoError(t, json.Unmarshal(bodies[1], &second))
	require.Equal(t, map[string]any{
		"mail_from": "sender@example.test", "return_path": bounceAddress, "rcpt_to": []any{"recipient@example.test"},
	}, first["envelope"])
	require.Equal(t, map[string]any{
		"mail_from": "sender@example.test", "rcpt_to": []any{"recipient@example.test"},
	}, second["envelope"])
	require.Equal(t, bounceAddress, rewritten.GetPayload().GetEnvelope().GetMailFrom(), "the task keeps the address delivery uses")
}

// Through a whole DATA transaction: the accept path rewrites the published task's reverse path, and
// the accepted event still reports the client's MAIL FROM, with the rewritten address as the
// return path.
func TestSessionDataAcceptedEventKeepsClientMailFrom(t *testing.T) {
	tenantID, listenerID, poolID := uuid.New(), uuid.New(), uuid.New()
	queries := &dbmocks.MockQuerier{}
	grantTestSendingDomain(queries)
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{TenantID: tenantID, DomainName: "example.test"}).Return(db.Domain{
		ID: testSendingDomainID, TenantID: tenantID, DomainName: "example.test",
		Status: new(verifiedSendingDomainStatus), SendingEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetIPPool(mock.Anything, poolID).Return(db.IpPool{ID: poolID, Status: "active"}, nil).Once()
	queries.EXPECT().GetDedicatedIPLease(mock.Anything, db.GetDedicatedIPLeaseParams{TenantID: tenantID, PoolID: poolID}).Return(db.DedicatedIpLease{TenantID: tenantID, PoolID: poolID}, nil).Once()
	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()
	tracer := otel.Tracer("smtp-submission-test")
	ctx, span := tracer.Start(context.Background(), "smtp.submission.test-session")
	defer span.End()

	const bounceAddress = "b+token@bounces.example.test"
	publisher := &recordingSubmissionPublisher{}
	egressPublisher, _ := testEgressPublisherWithSigner(t, publisher, queries, bounceSigner{address: bounceAddress})
	metrics, err := newMetrics(otel.Meter("smtp-submission-test"))
	require.NoError(t, err)
	builder, err := mailnotify.BuilderFromConfig(config.MailNotify{
		RawMessageBaseURL: "https://raw.example.test", TokenIssuer: "corbie-test", TokenAudience: "raw-message-test",
		TokenTTLSeconds: int((25 * time.Hour).Seconds()),
		Signing:         config.HMACKeyRing{ActiveKID: "key-1", Keys: []config.HMACKey{{KID: "key-1", Secret: "test-signing-key-with-enough-bytes-for-hmac"}}},
	})
	require.NoError(t, err)
	transport := &notificationRecorder{}
	notifications, err := mailnotify.NewPublisher(transport, func(context.Context, string, string) (bool, error) { return true, nil })
	require.NoError(t, err)
	session := &session{
		logger: slog.New(slog.DiscardHandler), tracer: tracer, ctx: ctx, span: span,
		sessionID: uuid.New().String(), domain: "submit.example.test", conn: conn, scratchDir: t.TempDir(), rules: queries,
		evaluator: routingtest.Script(t, listenerType, `local deps = { pool = { "dev-pool" } }
function handle(mail, corbie)
  return corbie.deliver:dedicated{ pool = "dev-pool" }
end`, map[string]string{"dev-pool": poolID.String()}),
		egressPublisher: egressPublisher, metrics: metrics, tenantID: tenantID,
		listener:      db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: listenerType, StreamType: "transactional"},
		notifications: mailnotify.ProducerOptions{Builder: builder, Publisher: notifications},
		bodyType:      ravenserver.Body7Bit, from: "sender@example.test", to: []string{"recipient@example.test"},
	}
	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: "To", Value: "recipient@example.test"},
		{Name: "Subject", Value: "Return path"},
	}
	require.NoError(t, headers.Validate())

	require.NoError(t, session.Data(ravenserver.MessageHeaders(headers.ToRaw()), strings.NewReader("body")))

	require.Len(t, publisher.tasks, 1)
	require.Equal(t, bounceAddress, publisher.tasks[0].GetPayload().GetEnvelope().GetMailFrom(), "delivery uses the rewritten reverse path")
	require.Equal(t, 1, transport.calls)
	var payload mailnotify.RequestPayload
	require.NoError(t, json.Unmarshal(transport.body, &payload))
	require.Equal(t, mailnotify.Envelope{
		MailFrom: "sender@example.test", ReturnPath: bounceAddress, RcptTo: []string{"recipient@example.test"},
	}, payload.Envelope)
	queries.AssertExpectations(t)
}
