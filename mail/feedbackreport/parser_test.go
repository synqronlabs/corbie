// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedbackreport

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
)

func TestParseDeliveryStatusHardBounce(t *testing.T) {
	raw := []byte("From: mailer-daemon@example.net\r\nContent-Type: multipart/report; report-type=delivery-status; boundary=dsn\r\n\r\n" +
		"--dsn\r\nContent-Type: text/plain\r\n\r\nfailed\r\n" +
		"--dsn\r\nContent-Type: message/delivery-status\r\n\r\nReporting-MTA: dns; mx.example.net\r\nOriginal-Envelope-Id: corbie.kid.nonce.sig\r\n\r\nFinal-Recipient: rfc822; user@example.com\r\nAction: failed\r\nStatus: 5.1.1\r\nDiagnostic-Code: smtp; 550 5.1.1 user unknown\r\n\r\n" +
		"--dsn--\r\n")

	report, err := Parse(raw)
	require.NoError(t, err)
	require.NotNil(t, report.Signal)
	assert.Equal(t, corbiev1.FeedbackSignalType_FEEDBACK_SIGNAL_TYPE_HARD_BOUNCE, report.Signal.Type)
	assert.Equal(t, SourceDSN, report.Signal.Source)
	assert.EqualValues(t, 550, report.Signal.SMTPStatusCode)
	assert.Equal(t, "5.1.1", report.Signal.EnhancedStatusCode)
	assert.Contains(t, report.Tokens, "kid.nonce.sig")
	require.Len(t, report.DSNRecipients, 1)
	assert.Equal(t, "rfc822; user@example.com", report.DSNRecipients[0].FinalRecipient)
	assert.Equal(t, "failed", report.DSNRecipients[0].Action)
	assert.EqualValues(t, 550, report.DSNRecipients[0].SMTPStatusCode)
	assert.Equal(t, "corbie.kid.nonce.sig", report.DSNRecipients[0].OriginalEnvelopeID)
}

func TestParseDeliveryStatusDelayedIgnored(t *testing.T) {
	raw := []byte("From: mailer-daemon@example.net\r\nContent-Type: multipart/report; report-type=delivery-status; boundary=dsn\r\n\r\n" +
		"--dsn\r\nContent-Type: message/delivery-status\r\n\r\nReporting-MTA: dns; mx.example.net\r\n\r\nFinal-Recipient: rfc822; user@example.com\r\nAction: delayed\r\nStatus: 4.2.0\r\nDiagnostic-Code: smtp; 451 try later\r\n\r\n" +
		"--dsn--\r\n")

	report, err := Parse(raw)
	require.NoError(t, err)
	assert.Nil(t, report.Signal)
	require.Len(t, report.DSNRecipients, 1)
	assert.Equal(t, "delayed", report.DSNRecipients[0].Action)
}

func TestParseARFAbuseComplaintWithOriginalHeaderToken(t *testing.T) {
	raw := []byte("From: fbl@example.net\r\nContent-Type: multipart/report; report-type=feedback-report; boundary=arf\r\n\r\n" +
		"--arf\r\nContent-Type: text/plain\r\n\r\ncomplaint\r\n" +
		"--arf\r\nContent-Type: message/feedback-report\r\n\r\nFeedback-Type: abuse\r\nUser-Agent: mx.example\r\n\r\n" +
		"--arf\r\nContent-Type: text/rfc822-headers\r\n\r\nMessage-ID: <m@example.com>\r\nX-Corbie-Feedback-ID: kid.nonce.sig\r\n\r\n" +
		"--arf--\r\n")

	report, err := Parse(raw)
	require.NoError(t, err)
	require.NotNil(t, report.Signal)
	assert.Equal(t, corbiev1.FeedbackSignalType_FEEDBACK_SIGNAL_TYPE_SPAM_COMPLAINT, report.Signal.Type)
	assert.Equal(t, SourceARF, report.Signal.Source)
	assert.Contains(t, report.Tokens, "kid.nonce.sig")
}
