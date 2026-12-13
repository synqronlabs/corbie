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
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/require"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	mailnotify "corbie.sh/notify"
	"corbie.sh/store/spool"
)

type notificationRecorder struct {
	calls   int
	subject string
	body    []byte
}

func (r *notificationRecorder) PublishBytes(_ context.Context, subject string, body []byte, _ ...messaging.PublishOption) error {
	r.calls++
	r.subject = subject
	r.body = append([]byte(nil), body...)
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
	sess := &session{logger: slog.New(slog.DiscardHandler), notifications: mailnotify.ProducerOptions{Builder: builder, Publisher: publisher}}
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
