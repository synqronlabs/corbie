// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package dsn

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildFailureDSN(t *testing.T) {
	raw, err := Build(Input{
		TaskID:             "4af90dd7-85b1-4d95-a56f-09153449a869",
		ReportingDomain:    "forward.example.test",
		OriginalMailFrom:   "sender@example.net",
		FinalRecipient:     "owner@example.org",
		OriginalRecipient:  "rfc822;alias@example.test",
		OriginalEnvelopeID: "envid-1",
		RemoteMTA:          "mx.example.org",
		SMTPCode:           550,
		EnhancedStatusCode: "5.1.1",
		Diagnostic:         "mailbox unavailable",
		ArrivalDate:        time.Unix(100, 0),
		AttemptDate:        time.Unix(200, 0),
		OriginalMessage:    []byte("From: sender@example.net\r\nSubject: hello\r\n\r\nbody"),
	})
	require.NoError(t, err)
	message := string(raw)
	assert.Contains(t, message, "Content-Type: multipart/report; report-type=delivery-status")
	assert.Contains(t, message, "Original-Envelope-ID: envid-1")
	assert.Contains(t, message, "Final-Recipient: rfc822;owner@example.org")
	assert.Contains(t, message, "Status: 5.1.1")
	assert.Contains(t, message, "Diagnostic-Code: smtp; 550 mailbox unavailable")
	assert.NotContains(t, message, "\r\nbody")
}

func TestBuildFullReturnIsCapped(t *testing.T) {
	raw, err := Build(Input{
		TaskID:           "4af90dd7-85b1-4d95-a56f-09153449a869",
		ReportingDomain:  "forward.example.test",
		OriginalMailFrom: "sender@example.net",
		FinalRecipient:   "owner@example.org",
		ReturnFull:       true,
		OriginalMessage:  []byte("From: sender@example.net\r\n\r\n" + strings.Repeat("x", MaxReturnedContentBytes)),
	})
	require.NoError(t, err)
	assert.NotContains(t, string(raw), strings.Repeat("x", 100))
}
