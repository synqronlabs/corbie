// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

func TestSMTPSubmissionE2ERepeatedRcptQueuesOneTask(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()

	sink, address, cleanup := startDevelopmentSubmissionServer(t, options)
	defer cleanup()

	tpConn, _, closeConn := newSubmissionRawTLSClient(t, address, options)
	defer closeConn()

	authSubmissionRawClient(t, tpConn, options)
	smtpCommand(t, tpConn, 250, "MAIL FROM:<sender@example.test>")
	smtpCommand(t, tpConn, 250, "RCPT TO:<recipient@example.test>")
	smtpCommand(t, tpConn, 250, "RCPT TO:<recipient@example.test>")
	writeSubmissionData(t, tpConn, fmt.Sprintf(
		"Date: %s\r\nFrom: sender@example.test\r\nTo: recipient@example.test\r\nSubject: dedupe\r\n\r\nhello\r\n",
		time.Now().UTC().Format(time.RFC1123Z),
	))
	smtpCommand(t, tpConn, 221, "QUIT")

	published := submissionE2ESMTPMessages(t, sink)
	require.Len(t, published, 1)
	task, ok := published[0].Message.(*events.SmtpEgressTask)
	require.True(t, ok)
	require.Len(t, task.GetPayload().GetEnvelope().GetRcptTo(), 1)
	assert.Equal(t, "recipient@example.test", task.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())
}

func TestSMTPSubmissionE2ERecipientLimitCountsDistinctRecipients(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()

	_, address, cleanup := startDevelopmentSubmissionServer(t, options)
	defer cleanup()

	tpConn, _, closeConn := newSubmissionRawTLSClient(t, address, options)
	defer closeConn()

	authSubmissionRawClient(t, tpConn, options)
	smtpCommand(t, tpConn, 250, "MAIL FROM:<sender@example.test>")
	for index := range maxSubmissionRecipients {
		smtpCommand(t, tpConn, 250, "RCPT TO:<recipient-%d@example.test>", index)
		smtpCommand(t, tpConn, 250, "RCPT TO:<recipient-%d@example.test>", index)
	}
	smtpCommand(t, tpConn, 452, "RCPT TO:<one-too-many@example.test>")
}
