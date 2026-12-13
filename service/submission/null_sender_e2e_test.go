// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

func nullSenderMessage(from string) string {
	return fmt.Sprintf(
		"Date: %s\r\nFrom: %s\r\nTo: recipient@example.test\r\nSubject: Read receipt\r\n\r\nyour message was displayed\r\n",
		time.Now().UTC().Format(time.RFC1123Z), from,
	)
}

func TestSMTPSubmissionE2EAcceptsNullSenderWithVerifiedFrom(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()

	sink, address, cleanup := startDevelopmentSubmissionServer(t, options)
	defer cleanup()

	tpConn, _, closeConn := newSubmissionRawTLSClient(t, address, options)
	defer closeConn()

	authSubmissionRawClient(t, tpConn, options)
	smtpCommand(t, tpConn, 250, "MAIL FROM:<>")
	smtpCommand(t, tpConn, 250, "RCPT TO:<recipient@example.test>")
	writeSubmissionData(t, tpConn, nullSenderMessage("user@example.test"))
	smtpCommand(t, tpConn, 221, "QUIT")

	published := submissionE2ESMTPMessages(t, sink)
	require.Len(t, published, 1)
	task, ok := published[0].Message.(*events.SmtpEgressTask)
	require.True(t, ok)
	assert.Empty(t, task.GetPayload().GetEnvelope().GetMailFrom(), "the null reverse path reaches delivery")
	assert.Equal(t, "example.test", task.GetStandardSigningDomain())
}

func TestSMTPSubmissionE2ERejectsNullSenderWithoutSingleVerifiedFrom(t *testing.T) {
	cases := map[string]string{
		"unverified From domain":  "user@unverified.test",
		"several From domains":    "user@example.test, other@second.test",
		"several From, one known": "user@example.test, other@unverified.test",
	}
	for name, from := range cases {
		t.Run(name, func(t *testing.T) {
			options := DefaultDevelopmentOptions()
			options.OutputDir = t.TempDir()
			options.VerifiedSendingDomains = []string{"example.test", "second.test"}

			sink, address, cleanup := startDevelopmentSubmissionServer(t, options)
			defer cleanup()

			tpConn, _, closeConn := newSubmissionRawTLSClient(t, address, options)
			defer closeConn()

			authSubmissionRawClient(t, tpConn, options)
			smtpCommand(t, tpConn, 250, "MAIL FROM:<>")
			smtpCommand(t, tpConn, 250, "RCPT TO:<recipient@example.test>")
			smtpCommand(t, tpConn, 354, "DATA")
			writer := tpConn.DotWriter()
			_, err := io.WriteString(writer, nullSenderMessage(from))
			require.NoError(t, err)
			require.NoError(t, writer.Close())
			readSMTPResponse(t, tpConn, 550)

			sink.mu.Lock()
			assert.Empty(t, sink.tasks)
			sink.mu.Unlock()
		})
	}
}
