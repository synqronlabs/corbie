package submission

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	mailnotify "corbie.sh/notify"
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

func TestSubmissionAcceptanceNotificationHasNoRawEmailAndHonorsSetting(t *testing.T) {
	root := t.TempDir()
	spoolPath := filepath.Join(root, "message.eml")
	require.NoError(t, os.WriteFile(spoolPath, []byte("From: sender@example.test\r\nTo: recipient@example.test\r\nSubject: outbound\r\n\r\nbody\r\n"), 0o600))
	tenantID, listenerID := uuid.NewString(), uuid.NewString()
	acceptedAt := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	task := &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{
			TaskId: "submission-task-1", TenantId: tenantID, ListenerId: listenerID,
			AcceptedAtUtc:   acceptedAt.Unix(),
			RoutingDecision: &events.RoutingDecision{TerminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER},
		},
		Payload: &events.Payload{
			SpoolPath: spoolPath, SizeBytes: int64(len("From: sender@example.test\r\nTo: recipient@example.test\r\nSubject: outbound\r\n\r\nbody\r\n")),
			Envelope: &events.Envelope{MailFrom: "sender@example.test", RcptTo: []*events.Recipient{{Address: "recipient@example.test"}}},
		},
	}
	builder, err := mailnotify.BuilderFromConfig(config.MailNotify{
		RawMessageBaseURL: "https://raw.example.test", TokenIssuer: "mxraven-test", TokenAudience: "raw-message-test",
		TokenTTLSeconds: int((25 * time.Hour).Seconds()),
		Signing:         config.HMACKeyRing{ActiveKID: "key-1", Keys: []config.HMACKey{{KID: "key-1", Secret: "test-signing-key-with-enough-bytes-for-hmac"}}},
	}, root)
	require.NoError(t, err)

	transport := &notificationRecorder{}
	publisher, err := mailnotify.NewPublisher(transport, func(context.Context, string, string) (bool, error) { return true, nil })
	require.NoError(t, err)
	sess := &session{notifications: mailnotify.ProducerOptions{Builder: builder, Publisher: publisher}}
	sess.publishAcceptanceNotifications(context.Background(), []*events.SmtpEgressTask{task}, acceptedAt)
	require.Equal(t, 1, transport.calls)
	require.Equal(t, mailnotify.EventSubject(tenantID, listenerID, mailnotify.KindAccepted), transport.subject)

	var submissionPayload mailnotify.RequestPayload
	require.NoError(t, json.Unmarshal(transport.body, &submissionPayload))
	require.Empty(t, submissionPayload.RawEmail)
	expected, err := builder.BuildAcceptancePayload(&events.AcceptedMessage{Metadata: task.GetMetadata(), Payload: task.GetPayload()}, 1, acceptedAt, false)
	require.NoError(t, err)
	require.Equal(t, expected, transport.body)

	disabledTransport := &notificationRecorder{}
	disabledPublisher, err := mailnotify.NewPublisher(disabledTransport, func(context.Context, string, string) (bool, error) { return false, nil })
	require.NoError(t, err)
	sess.notifications.Publisher = disabledPublisher
	sess.publishAcceptanceNotifications(context.Background(), []*events.SmtpEgressTask{task}, acceptedAt)
	require.Zero(t, disabledTransport.calls)
}
