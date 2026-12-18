// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	ravenserver "github.com/synqronlabs/raven/server"

	"corbie.sh/config"
	"corbie.sh/mail/feedbacktoken"
	"corbie.sh/mail/srs"
	"corbie.sh/ratelimit"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

var errBackendDown = errors.New("valkey: connection refused")

func requireSMTPError(t *testing.T, err error, code int, enhanced ravenserver.EnhancedCode, message string) {
	t.Helper()
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, code, smtpErr.Code)
	assert.Equal(t, enhanced, smtpErr.EnhancedCode)
	assert.Equal(t, message, smtpErr.Message)
}

func loggingSession(sess *session) *bytes.Buffer {
	var logs bytes.Buffer
	sess.logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})).
		With("session_id", sess.sessionID, "remote_ip", "192.0.2.10")
	return &logs
}

func TestRateLimitRepliesKeepARefusalApartFromALimiterFailure(t *testing.T) {
	refused := &ratelimit.Error{Bucket: "mta:source:192.0.2.10:rcpt"}

	assert.Equal(t, "rate_limited", rateLimitReason(refused, "rate_limited"))
	assert.Equal(t, reasonRateLimiterUnavailable, rateLimitReason(errBackendDown, "rate_limited"))

	requireSMTPError(t, smtpRateLimitCommandError(refused), 451, ravenserver.EnhancedCode{4, 7, 0}, "temporarily rate limited")
	requireSMTPError(t, smtpRateLimitCommandError(errBackendDown), 451, ravenserver.EnhancedCode{4, 3, 0}, "temporary local failure")
	requireSMTPError(t, smtpRateLimitSessionError(refused), 421, ravenserver.EnhancedCode{4, 7, 0}, "service temporarily rate limited")
	requireSMTPError(t, smtpRateLimitSessionError(errBackendDown), 421, ravenserver.EnhancedCode{4, 3, 0}, "service temporarily unavailable")
}

func TestSessionRcptLogsALimiterFailureWithItsSource(t *testing.T) {
	sess := newTestSession(dbmocks.NewMockQuerier(t))
	sess.limits = &rejectingAdmissionLimiter{err: errBackendDown}
	sess.limitCfg = config.SMTPMTARateLimits{Enabled: true}
	logs := loggingSession(sess)

	err := sess.Rcpt("user@example.org", nil)

	requireSMTPError(t, err, 451, ravenserver.EnhancedCode{4, 3, 0}, "temporary local failure")
	out := logs.String()
	assert.Contains(t, out, `"level":"ERROR"`)
	assert.Contains(t, out, `"msg":"smtp mta rate limiter unavailable; answered with a temporary failure"`)
	assert.Contains(t, out, `"command":"RCPT"`)
	assert.Contains(t, out, `"reason":"rate_limiter_unavailable"`)
	assert.Contains(t, out, `"remote_ip":"192.0.2.10"`)
	assert.Contains(t, out, errBackendDown.Error())
}

func TestSessionRcptDoesNotReportARefusalAsAnOutage(t *testing.T) {
	sess := newTestSession(dbmocks.NewMockQuerier(t))
	sess.limits = &rejectingAdmissionLimiter{err: &ratelimit.Error{Bucket: "mta:source:192.0.2.10:rcpt"}}
	sess.limitCfg = config.SMTPMTARateLimits{Enabled: true}
	logs := loggingSession(sess)

	err := sess.Rcpt("user@example.org", nil)

	requireSMTPError(t, err, 451, ravenserver.EnhancedCode{4, 7, 0}, "temporarily rate limited")
	assert.NotContains(t, logs.String(), `"level":"ERROR"`)
	assert.Contains(t, logs.String(), `"msg":"smtp mta rate limit refused"`)
}

func TestSessionDataLogsALimiterFailureWithASupportReference(t *testing.T) {
	sess := newDataTestSession(t, dbmocks.NewMockQuerier(t), acceptedRecipient{address: "user@example.org"})
	sess.limits = &rejectingAdmissionLimiter{err: errBackendDown}
	sess.limitCfg = config.SMTPMTARateLimits{Enabled: true}
	logs := loggingSession(sess)

	err := sess.Data([]byte("Subject: hello\r\n"), strings.NewReader("body"))

	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{4, 3, 0}, smtpErr.EnhancedCode)
	assert.Contains(t, smtpErr.Message, "support_ref=")
	out := logs.String()
	assert.Contains(t, out, `"msg":"smtp mta transaction failed"`)
	assert.Contains(t, out, `"reason":"rate_limiter_unavailable"`)
	assert.Contains(t, out, errBackendDown.Error())
}

func TestSessionRcptAnswersAFeedbackLookupFailureTemporarily(t *testing.T) {
	token := "kid.nonce.sig"
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetFeedbackDeliveryRefByTokenHash(mock.Anything, feedbacktoken.DeliveryTokenHash(token)).
		Return(db.FeedbackDeliveryRef{}, errBackendDown).Once()
	sess := newTestSession(queries)
	logs := loggingSession(sess)

	err := sess.Rcpt("b+"+token+"@bounces.example.test", nil)

	requireSMTPError(t, err, 451, ravenserver.EnhancedCode{4, 3, 0}, "unable to resolve feedback recipient")
	assert.Empty(t, sess.acceptedRecipients)
	out := logs.String()
	assert.Contains(t, out, `"reason":"feedback_token_lookup_failed"`)
	assert.Contains(t, out, `"recipient_domain":"bounces.example.test"`)
	assert.Contains(t, out, errBackendDown.Error())
	assert.NotContains(t, out, token)
}

func TestSessionRcptLogsAnSRSLookupFailureWithoutTheToken(t *testing.T) {
	now := time.Now().UTC()
	rewriter, err := srs.New("forward.example.test", []byte(strings.Repeat("a", 32)))
	require.NoError(t, err)
	srsAddress, tokenHash, err := rewriter.ForwardOpaque("sender@example.net", "tenant/task", now)
	require.NoError(t, err)
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetForwardingSRSRefByTokenHash(mock.Anything, tokenHash).Return(db.ForwardingSrsRef{}, errBackendDown).Once()
	sess := newTestSession(queries)
	sess.forwardingSRS = rewriter
	sess.forwardingDomain = "forward.example.test"
	logs := loggingSession(sess)
	require.NoError(t, sess.Mail("<>", nil))

	err = sess.Rcpt(srsAddress, nil)

	requireSMTPError(t, err, 451, ravenserver.EnhancedCode{4, 3, 0}, "unable to resolve SRS return recipient")
	out := logs.String()
	assert.Contains(t, out, `"reason":"srs_return_lookup_failed"`)
	assert.Contains(t, out, `"recipient_domain":"forward.example.test"`)
	assert.Contains(t, out, errBackendDown.Error())
	localPart, _, _ := strings.Cut(srsAddress, "@")
	assert.NotContains(t, out, localPart)
}
