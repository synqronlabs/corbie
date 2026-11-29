package mta

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	ravenserver "github.com/synqronlabs/raven/server"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	mailnotify "corbie.sh/notify"
	db "corbie.sh/store/postgres/gen"
)

type notificationRecorder struct {
	subject string
	body    []byte
	calls   int
}

func (r *notificationRecorder) PublishBytes(_ context.Context, subject string, body []byte, _ ...messaging.PublishOption) error {
	r.calls++
	r.subject = subject
	r.body = append([]byte(nil), body...)
	return nil
}

func TestMTAAcceptanceNotificationCarriesRawAccess(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	messagePath := filepath.Join(root, "work.eml")
	require.NoError(t, os.WriteFile(messagePath, []byte("From: sender@example.test\r\nTo: recipient@example.test\r\nSubject: inbound\r\n\r\nbody\r\n"), 0o600))
	tenantID, listenerID := uuid.New(), uuid.New()
	acceptedAt := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	input := mtaTaskInput{
		acceptedAt: acceptedAt, spoolRoot: root, sessionID: "session-1", transactionRef: "message-1",
		messagePath: messagePath, mailFrom: "sender@example.test",
		authenticationResultsHeader: "Authentication-Results: mx.example.test; spf=pass smtp.mailfrom=example.test\r\n",
		recipient:                   acceptedRecipient{address: "recipient@example.test", route: db.InboundRoute{TenantID: tenantID}},
		listener:                    db.Listener{ID: listenerID, StreamType: "transactional"},
		bodyType:                    ravenserver.Body7Bit,
		routingDecision:             routingDecision{TerminalAction: actionRelay, UsedListenerDefault: true},
		terminalAction:              events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY,
	}
	transport := &notificationRecorder{}
	publisher, err := mailnotify.NewPublisher(transport, func(context.Context, string, string) (bool, error) { return true, nil })
	require.NoError(t, err)
	builder, err := mailnotify.BuilderFromConfig(config.MailNotify{
		RawMessageBaseURL: "https://raw.example.test", TokenIssuer: "mxraven-test", TokenAudience: "raw-message-test",
		TokenTTLSeconds: int((25 * time.Hour).Seconds()),
		Signing:         config.HMACKeyRing{ActiveKID: "key-1", Keys: []config.HMACKey{{KID: "key-1", Secret: "test-signing-key-with-enough-bytes-for-hmac"}}},
	}, root)
	require.NoError(t, err)

	sess := &session{
		logger:        slog.New(slog.NewTextHandler(os.Stderr, nil)),
		notifications: mailnotify.ProducerOptions{Builder: builder, Publisher: publisher},
	}
	sess.publishAcceptanceNotifications(ctx, []mtaTaskInput{input}, acceptedAt)
	require.Equal(t, 1, transport.calls)
	require.Equal(t, mailnotify.EventSubject(tenantID.String(), listenerID.String(), mailnotify.KindAccepted), transport.subject)

	var payload mailnotify.RequestPayload
	require.NoError(t, json.Unmarshal(transport.body, &payload))
	require.Contains(t, payload.RawEmail.URL, "/messages/")
	require.Equal(t, acceptedAt.Add(25*time.Hour).Unix(), payload.RawEmail.ExpiresAtUTC)

	var authenticationResults string
	for _, header := range payload.Headers {
		if header.Name == "Authentication-Results" {
			authenticationResults = header.Value
			break
		}
	}
	require.Contains(t, authenticationResults, "spf=pass smtp.mailfrom=example.test")

	spoolPaths, err := filepath.Glob(filepath.Join(root, "tenants", tenantID.String(), "listeners", listenerID.String(), "*", "*", "*", "*", "*.eml"))
	require.NoError(t, err)
	require.Len(t, spoolPaths, 1)
	spool, err := os.ReadFile(spoolPaths[0])
	require.NoError(t, err)
	digest := sha256.Sum256(spool)
	require.Equal(t, hex.EncodeToString(digest[:]), payload.RawEmail.SHA256Hex)
	require.Equal(t, int64(len(spool)), payload.RawEmail.SizeBytes)
}

func TestMTAAcceptanceNotificationRespectsDisabledListenerSetting(t *testing.T) {
	root := t.TempDir()
	messagePath := filepath.Join(root, "work.eml")
	require.NoError(t, os.WriteFile(messagePath, []byte("From: sender@example.test\r\n\r\nbody\r\n"), 0o600))
	tenantID, listenerID := uuid.New(), uuid.New()
	acceptedAt := time.Now().UTC()
	transport := &notificationRecorder{}
	publisher, err := mailnotify.NewPublisher(transport, func(context.Context, string, string) (bool, error) { return false, nil })
	require.NoError(t, err)
	builder, err := mailnotify.BuilderFromConfig(config.MailNotify{
		RawMessageBaseURL: "https://raw.example.test", TokenIssuer: "mxraven-test", TokenAudience: "raw-message-test",
		TokenTTLSeconds: int((25 * time.Hour).Seconds()),
		Signing:         config.HMACKeyRing{ActiveKID: "key-1", Keys: []config.HMACKey{{KID: "key-1", Secret: "test-signing-key-with-enough-bytes-for-hmac"}}},
	}, root)
	require.NoError(t, err)
	input := mtaTaskInput{
		acceptedAt: acceptedAt, spoolRoot: root, sessionID: "session-1", transactionRef: "message-2", messagePath: messagePath,
		mailFrom: "sender@example.test", recipient: acceptedRecipient{address: "recipient@example.test", route: db.InboundRoute{TenantID: tenantID}},
		listener: db.Listener{ID: listenerID}, bodyType: ravenserver.Body7Bit, terminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY,
		routingDecision: routingDecision{TerminalAction: actionRelay},
	}
	sess := &session{logger: slogDiscardLogger(), notifications: mailnotify.ProducerOptions{Builder: builder, Publisher: publisher}}
	sess.publishAcceptanceNotifications(context.Background(), []mtaTaskInput{input}, acceptedAt)
	require.Zero(t, transport.calls)
}

func slogDiscardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestMTAEgressMetadataCarriesAcceptanceCorrelation(t *testing.T) {
	tenantID, listenerID := uuid.New(), uuid.New()
	input := mtaTaskInput{
		acceptedAt:      time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC),
		transactionRef:  "message-1",
		recipient:       acceptedRecipient{address: "recipient@example.test", route: db.InboundRoute{TenantID: tenantID}},
		listener:        db.Listener{ID: listenerID, StreamType: "transactional"},
		routingDecision: routingDecision{TerminalAction: actionRelay},
		terminalAction:  events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY,
	}
	// The loop computes the same ID before it builds every egress task for the
	// recipient context, so an attempt on any of those tasks joins back to the
	// accepted event.
	acceptedTaskID := input.acceptedEventTaskID()
	input.acceptedTaskID = acceptedTaskID

	metadata := input.metadata(input.taskID("smtp", events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY.String(), input.recipient.address))

	require.Equal(t, acceptedTaskID, metadata.GetAcceptedTaskId())
	require.NotEqual(t, metadata.GetTaskId(), metadata.GetAcceptedTaskId())
}

func TestMTAGeneratedTaskOmitsAcceptanceCorrelation(t *testing.T) {
	tenantID, listenerID := uuid.New(), uuid.New()
	input := mtaTaskInput{
		acceptedAt:      time.Now().UTC(),
		transactionRef:  "message-1",
		recipient:       acceptedRecipient{address: "recipient@example.test", route: db.InboundRoute{TenantID: tenantID}},
		listener:        db.Listener{ID: listenerID, StreamType: "transactional"},
		routingDecision: routingDecision{TerminalAction: actionRelay},
		terminalAction:  events.TerminalActionType_TERMINAL_ACTION_TYPE_SRS_RETURN,
	}

	require.Nil(t, input.metadata("task-1").AcceptedTaskId)
}
