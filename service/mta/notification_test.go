// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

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

	"uuid"

	"github.com/stretchr/testify/require"
	ravenserver "github.com/synqronlabs/raven/server"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	mailnotify "corbie.sh/notify"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil/spooltest"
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
		acceptedAt: acceptedAt, scratchDir: root, sessionID: "session-1", transactionRef: "message-1",
		messagePath: messagePath, mailFrom: "sender@example.test",
		authenticationResultsHeader: "Authentication-Results: mx.example.test; spf=pass smtp.mailfrom=example.test\r\n",
		recipient:                   acceptedRecipient{address: "recipient@example.test", route: db.InboundRoute{TenantID: tenantID}},
		listener:                    db.Listener{ID: listenerID, StreamType: "transactional"},
		bodyType:                    ravenserver.Body7Bit,
		routingDecision:             routingDecision{TerminalAction: actionRelay, UsedListenerDefault: true},
		terminalAction:              events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY,
		copies:                      newScratchCopies(root, "session-1", acceptedAt),
	}
	stored := acceptCopiesForTest(t, input.copies, &input)
	transport := &notificationRecorder{}
	publisher, err := mailnotify.NewPublisher(transport, func(context.Context, string, string) (bool, error) { return true, nil })
	require.NoError(t, err)
	builder, err := mailnotify.BuilderFromConfig(config.MailNotify{
		RawMessageBaseURL: "https://raw.example.test", TokenIssuer: "corbie-test", TokenAudience: "raw-message-test",
		TokenTTLSeconds: int((25 * time.Hour).Seconds()),
		Signing:         config.HMACKeyRing{ActiveKID: "key-1", Keys: []config.HMACKey{{KID: "key-1", Secret: "test-signing-key-with-enough-bytes-for-hmac"}}},
	})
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

	// The raw email is the stored copy: its digest and size are the object's.
	digest := sha256.Sum256(stored)
	require.Equal(t, hex.EncodeToString(digest[:]), payload.RawEmail.SHA256Hex)
	require.Equal(t, int64(len(stored)), payload.RawEmail.SizeBytes)
}

// acceptCopiesForTest prepares input's copy and stores it, as DATA does before it notifies, and
// returns the stored bytes.
func acceptCopiesForTest(t *testing.T, copies *scratchCopies, input *mtaTaskInput) []byte {
	t.Helper()
	prepared, err := input.prepareCopy()
	require.NoError(t, err)
	memory := &spooltest.Spool{}
	prepared.object, err = memory.PutFile(t.Context(), "tenant/2026-10-13/"+prepared.messageID.String(), prepared.path)
	require.NoError(t, err)
	stored, ok := memory.Get(prepared.object.Key)
	require.True(t, ok)
	require.Len(t, copies.pending(), 1)
	return stored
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
		RawMessageBaseURL: "https://raw.example.test", TokenIssuer: "corbie-test", TokenAudience: "raw-message-test",
		TokenTTLSeconds: int((25 * time.Hour).Seconds()),
		Signing:         config.HMACKeyRing{ActiveKID: "key-1", Keys: []config.HMACKey{{KID: "key-1", Secret: "test-signing-key-with-enough-bytes-for-hmac"}}},
	})
	require.NoError(t, err)
	input := mtaTaskInput{
		acceptedAt: acceptedAt, scratchDir: root, sessionID: "session-1", transactionRef: "message-2", messagePath: messagePath,
		mailFrom: "sender@example.test", recipient: acceptedRecipient{address: "recipient@example.test", route: db.InboundRoute{TenantID: tenantID}},
		listener: db.Listener{ID: listenerID}, bodyType: ravenserver.Body7Bit, terminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY,
		routingDecision: routingDecision{TerminalAction: actionRelay},
		copies:          newScratchCopies(root, "session-2", acceptedAt),
	}
	acceptCopiesForTest(t, input.copies, &input)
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
