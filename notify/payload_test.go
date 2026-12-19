// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"crypto/sha256"
	"encoding/json"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	rawmessage "corbie.sh/rawtoken"
)

func TestStoredAcceptancePayloadRawAccessAndWebhookParity(t *testing.T) {
	const rawMessage = "From: sender@example.test\r\nTo: recipient@example.test\r\nSubject: hello\r\nContent-Type: text/plain\r\n\r\nbody\r\n"
	hashed := sha256.Sum256([]byte(rawMessage))
	parsedMessage, err := mail.ReadMessage(strings.NewReader(rawMessage))
	require.NoError(t, err)
	const signingKey = "a-valid-test-signing-key-that-is-at-least-thirty-two-bytes"
	builder, err := BuilderFromConfig(config.MailNotify{
		RawMessageBaseURL: "https://raw.example.test",
		TokenIssuer:       "corbie-test",
		TokenAudience:     "raw-message-test",
		TokenTTLSeconds:   int((25 * time.Hour).Seconds()),
		Signing: config.HMACKeyRing{
			ActiveKID: "test-key",
			Keys:      []config.HMACKey{{KID: "test-key", Secret: signingKey}},
		},
	})
	require.NoError(t, err)

	revisionID := "0190b5b4-0000-7000-8000-0000000000aa"
	task := &events.AcceptedMessage{
		Metadata: &events.EgressMetadata{
			TaskId: "task-1", TenantId: "tenant-1", ListenerId: "listener-1", AcceptedAtUtc: 1_800_000_000,
			RoutingDecision: &events.RoutingDecision{
				TerminalAction:   events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER,
				ScriptRevisionId: &revisionID,
				ScriptRevision:   3,
				Intents:          []*events.RoutingIntent{{Kind: "header.set", Header: "X-Seen", Value: "1"}},
				Skipped:          []*events.RoutingSkippedIntent{{Intent: &events.RoutingIntent{Kind: "header.set", Header: "Subject"}, Reason: "header is covered by a passing DKIM signature"}},
				Log:              []string{"hello from the script"},
			},
			MessageRef: "message-ref-1",
		},
		Payload: &events.Payload{
			SpoolKey: "tenant/listener/message.eml", Sha256: hashed[:], SizeBytes: int64(len(rawMessage)),
			Envelope: &events.Envelope{MailFrom: "sender@example.test", RcptTo: []*events.Recipient{{Address: "recipient@example.test"}}},
		},
	}
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	acceptedBody, err := builder.BuildStoredAcceptancePayload(task, parsedMessage.Header, 1, now, true)
	require.NoError(t, err)

	var payload RequestPayload
	require.NoError(t, json.Unmarshal(acceptedBody, &payload))
	require.Equal(t, "message-ref-1", payload.MessageRef)
	require.Equal(t, Envelope{MailFrom: "sender@example.test", RcptTo: []string{"recipient@example.test"}}, payload.Envelope)
	require.NotContains(t, string(acceptedBody), "return_path", "return_path is omitted when no rewrite applied")
	require.Equal(t, revisionID, payload.RoutingDecision.ScriptRevisionID)
	require.Equal(t, int32(3), payload.RoutingDecision.ScriptRevision)
	require.Equal(t, []string{"hello from the script"}, payload.RoutingDecision.Log)
	require.Equal(t, "header.set", payload.RoutingDecision.Intents[0].Kind)
	require.Equal(t, "header is covered by a passing DKIM signature", payload.RoutingDecision.Skipped[0].Reason)
	require.Equal(t, "https://raw.example.test/messages/task-1.eml", payload.RawEmail.URL)
	require.Equal(t, "Bearer", payload.RawEmail.TokenType)
	require.Equal(t, now.Add(25*time.Hour).Unix(), payload.RawEmail.ExpiresAtUTC)

	claims := &rawmessage.Claims{}
	parsed, err := jwt.ParseWithClaims(payload.RawEmail.AccessToken, claims, func(token *jwt.Token) (any, error) {
		require.Equal(t, jwt.SigningMethodHS256, token.Method)
		require.Equal(t, "test-key", token.Header["kid"])
		return []byte(signingKey), nil
	}, jwt.WithIssuer("corbie-test"), jwt.WithAudience("raw-message-test"), jwt.WithTimeFunc(func() time.Time { return now }))
	require.NoError(t, err)
	require.True(t, parsed.Valid)
	require.Equal(t, "task-1", claims.TaskID)
	require.Equal(t, "tenant-1", claims.TenantID)
	require.Equal(t, "listener-1", claims.ListenerID)
	require.Equal(t, "tenant/listener/message.eml", claims.SpoolKey)

	submissionBody, err := builder.BuildStoredAcceptancePayload(task, parsedMessage.Header, 1, now, false)
	require.NoError(t, err)
	var submissionPayload RequestPayload
	require.NoError(t, json.Unmarshal(submissionBody, &submissionPayload))
	require.Empty(t, submissionPayload.RawEmail)
	payload.RawEmail = RawEmail{}
	expected, err := json.Marshal(payload)
	require.NoError(t, err)
	require.Equal(t, expected, submissionBody)
}

func TestAcceptancePayloadReportsReturnPathBesideMailFrom(t *testing.T) {
	rawMessage := "From: sender@example.test\r\nSubject: hello\r\n\r\nbody\r\n"
	hashed := sha256.Sum256([]byte(rawMessage))
	builder, err := NewBuilder(BuilderConfig{
		RawMessageURL: "https://raw.example.test", Issuer: "corbie-test", Audience: "raw-message-test",
		TokenTTL: time.Hour, KeyID: "test-key", SigningKey: []byte("test-signing-key-with-enough-bytes"),
	})
	require.NoError(t, err)
	task := &events.AcceptedMessage{
		Metadata: &events.EgressMetadata{TaskId: "task-1", TenantId: "tenant-1", ListenerId: "listener-1"},
		Payload: &events.Payload{
			SpoolKey: "tenant/listener/message.eml", Sha256: hashed[:], SizeBytes: int64(len(rawMessage)),
			Envelope: &events.Envelope{MailFrom: "sender@example.test", RcptTo: []*events.Recipient{{Address: "recipient@example.test"}}},
		},
		ReturnPath: "b+token@bounces.example.test",
	}

	body, err := builder.BuildStoredAcceptancePayload(task, mail.Header{}, 1, time.Unix(1_800_000_000, 0), false)
	require.NoError(t, err)

	var payload struct {
		Envelope map[string]any `json:"envelope"`
	}
	require.NoError(t, json.Unmarshal(body, &payload))
	require.Equal(t, map[string]any{
		"mail_from": "sender@example.test", "return_path": "b+token@bounces.example.test", "rcpt_to": []any{"recipient@example.test"},
	}, payload.Envelope)
}
