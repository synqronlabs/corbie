// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/smtp"
	"net/textproto"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"corbie.sh/routing/runtime/routingtest"
	"corbie.sh/testutil/spooltest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	"corbie.sh/credentials"
)

func TestSMTPSubmissionE2EAcceptsMessageWithDevelopmentFixtures(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()

	server := startDevelopmentSubmission(t, options, nil)
	sink, address := server.sink, server.address
	defer server.cleanup()

	client := newSubmissionSMTPClient(t, address, options)
	clientClosed := false
	defer func() {
		if clientClosed {
			return
		}
		require.NoError(t, client.Close())
	}()

	require.NoError(t, client.Mail("sender@example.test"))
	require.NoError(t, client.Rcpt("recipient@example.test"))

	writer, err := client.Data()
	require.NoError(t, err)
	_, err = fmt.Fprintf(writer,
		"Date: %s\r\nFrom: sender@example.test\r\nTo: recipient@example.test\r\nSubject: E2E accept\r\n\r\nhello from e2e\r\n",
		time.Now().UTC().Format(time.RFC1123Z),
	)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	require.NoError(t, client.Quit())
	clientClosed = true

	publishedMessages := submissionE2ESMTPMessages(t, sink)
	require.Len(t, publishedMessages, 1)
	published := publishedMessages[0]

	task, ok := published.Message.(*events.SmtpEgressTask)
	require.True(t, ok)
	assert.Equal(t, smtpEgressPoolSubjectPrefix+defaultDevelopmentPoolID.String(), published.Subject)
	assert.Equal(t, events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD, task.GetSigningPolicy())
	assert.Nil(t, task.GetArcSealContext())
	assert.Equal(t, "sender@example.test", task.GetPayload().GetEnvelope().GetMailFrom())
	require.Len(t, task.GetPayload().GetEnvelope().GetRcptTo(), 1)
	assert.Equal(t, "recipient@example.test", task.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())
	assert.NotEmpty(t, task.GetPayload().GetSpoolKey())

	headers, body := storedMessageParts(t, server.stored, task)
	assert.Equal(t, "sender@example.test", headers.Get("From"))
	assert.NotEmpty(t, headers.Get(messageIDHeader))
	assert.NotEmpty(t, headers.Get(submissionMessageIDHdr))
	assert.Equal(t, 1, headers.Count(messageIDHeader))
	assert.Equal(t, 1, headers.Count(submissionMessageIDHdr))
	assert.Contains(t, string(body), "hello from e2e")
	stored, _ := server.stored.Get(task.GetPayload().GetSpoolKey())
	assert.EqualValues(t, len(stored), task.GetPayload().GetSizeBytes())
	assert.Positive(t, proto.Size(task))
}

func TestSMTPSubmissionE2ERejectsMessageWhenDevelopmentRuleMatches(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()

	sink, address, cleanup := startDevelopmentSubmissionServer(t, options)
	defer cleanup()

	client := newSubmissionSMTPClient(t, address, options)
	defer func() { require.NoError(t, client.Close()) }()

	require.NoError(t, client.Mail("sender@example.test"))
	require.NoError(t, client.Rcpt("recipient@example.test"))

	writer, err := client.Data()
	require.NoError(t, err)
	_, err = fmt.Fprintf(writer,
		"Date: %s\r\nFrom: sender@example.test\r\nTo: recipient@example.test\r\nSubject: E2E reject\r\nX-Dev-Route: reject\r\n\r\nthis message should be rejected\r\n",
		time.Now().UTC().Format(time.RFC1123Z),
	)
	require.NoError(t, err)
	err = writer.Close()
	require.Error(t, err)

	var smtpErr *textproto.Error
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 554, smtpErr.Code)
	assert.Contains(t, smtpErr.Msg, "development reject rule triggered")

	sink.mu.Lock()
	assert.Empty(t, sink.tasks)
	sink.mu.Unlock()
}

func TestSMTPSubmissionE2EAdvertisesAndPersistsRequireTLS(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()

	sink, address, cleanup := startDevelopmentSubmissionServer(t, options)
	defer cleanup()

	tpConn, extensions, closeConn := newSubmissionRawTLSClient(t, address, options)
	defer closeConn()

	_, hasRequireTLS := extensions["REQUIRETLS"]
	assert.True(t, hasRequireTLS)
	_, hasDSN := extensions["DSN"]
	assert.False(t, hasDSN)

	authSubmissionRawClient(t, tpConn, options)
	smtpCommand(t, tpConn, 250, "MAIL FROM:<sender@example.test> REQUIRETLS")
	smtpCommand(t, tpConn, 250, "RCPT TO:<recipient@example.test>")
	dataResponse := writeSubmissionData(
		t,
		tpConn,
		fmt.Sprintf(
			"Date: %s\r\nFrom: sender@example.test\r\nTo: recipient@example.test\r\nSubject: REQUIRETLS\r\n\r\nrequire tls e2e\r\n",
			time.Now().UTC().Format(time.RFC1123Z),
		),
	)
	smtpCommand(t, tpConn, 221, "QUIT")

	publishedMessages := submissionE2ESMTPMessages(t, sink)
	require.Len(t, publishedMessages, 1)
	published := publishedMessages[0]

	task, ok := published.Message.(*events.SmtpEgressTask)
	require.True(t, ok)
	assert.Equal(t, "2.0.0 accepted; message_ref="+task.GetMetadata().GetMessageRef(), dataResponse)
	require.NotNil(t, task.GetPayload())
	require.NotNil(t, task.GetPayload().GetEnvelope())
	assert.True(t, task.GetPayload().GetEnvelope().GetRequireTls())
}

func TestSMTPSubmissionE2EAdvertisesAndPersistsDeliveryBy(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()

	sink, address, cleanup := startDevelopmentSubmissionServer(t, options)
	defer cleanup()

	tpConn, extensions, closeConn := newSubmissionRawTLSClient(t, address, options)
	defer closeConn()

	deliverByMinimum, hasDeliverBy := extensions["DELIVERBY"]
	assert.True(t, hasDeliverBy)
	assert.Equal(t, strconv.Itoa(deliveryByMinSeconds), deliverByMinimum)

	authSubmissionRawClient(t, tpConn, options)
	smtpCommand(t, tpConn, 250, "MAIL FROM:<sender@example.test> BY=%d;RT", deliveryByMinSeconds+300)
	smtpCommand(t, tpConn, 250, "RCPT TO:<recipient@example.test>")
	writeSubmissionData(
		t,
		tpConn,
		fmt.Sprintf(
			"Date: %s\r\nFrom: sender@example.test\r\nTo: recipient@example.test\r\nSubject: DELIVERBY\r\n\r\ndeliver by e2e\r\n",
			time.Now().UTC().Format(time.RFC1123Z),
		),
	)
	smtpCommand(t, tpConn, 221, "QUIT")

	publishedMessages := submissionE2ESMTPMessages(t, sink)
	require.Len(t, publishedMessages, 1)
	published := publishedMessages[0]

	task, ok := published.Message.(*events.SmtpEgressTask)
	require.True(t, ok)
	require.NotNil(t, task.GetPayload())
	require.NotNil(t, task.GetPayload().GetEnvelope())
	require.NotNil(t, task.GetPayload().GetEnvelope().GetDeliveryBy())
	assert.EqualValues(t, deliveryByMinSeconds+300, task.GetPayload().GetEnvelope().GetDeliveryBy().GetSeconds())
	assert.Equal(t, events.DeliveryByMode_DELIVERY_BY_MODE_RETURN, task.GetPayload().GetEnvelope().GetDeliveryBy().GetMode())
	assert.True(t, task.GetPayload().GetEnvelope().GetDeliveryBy().GetTrace())
}

func TestSMTPSubmissionE2EBDATReturnsFreshMessageReference(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()

	sink, address, cleanup := startDevelopmentSubmissionServer(t, options)
	defer cleanup()

	tpConn, extensions, closeConn := newSubmissionRawTLSClient(t, address, options)
	defer closeConn()
	_, hasChunking := extensions["CHUNKING"]
	require.True(t, hasChunking)
	authSubmissionRawClient(t, tpConn, options)

	smtpCommand(t, tpConn, 250, "MAIL FROM:<sender@example.test>")
	smtpCommand(t, tpConn, 250, "RCPT TO:<first@example.test>")
	firstMessage := fmt.Sprintf(
		"Date: %s\r\nFrom: sender@example.test\r\nTo: first@example.test\r\nSubject: first BDAT\r\n\r\nfirst body\r\n",
		time.Now().UTC().Format(time.RFC1123Z),
	)
	cut := len(firstMessage) / 2
	firstChunkResponse := writeSubmissionBDATChunk(t, tpConn, firstMessage[:cut], false)
	assert.Contains(t, firstChunkResponse, "bytes received")
	firstResponse := writeSubmissionBDATChunk(t, tpConn, firstMessage[cut:], true)
	assert.True(t, strings.HasPrefix(firstResponse, "2.0.0 accepted; message_ref="))

	smtpCommand(t, tpConn, 250, "MAIL FROM:<sender@example.test>")
	smtpCommand(t, tpConn, 250, "RCPT TO:<second@example.test>")
	secondResponse := writeSubmissionData(
		t,
		tpConn,
		fmt.Sprintf(
			"Date: %s\r\nFrom: sender@example.test\r\nTo: second@example.test\r\nSubject: second DATA\r\n\r\nsecond body\r\n",
			time.Now().UTC().Format(time.RFC1123Z),
		),
	)
	assert.True(t, strings.HasPrefix(secondResponse, "2.0.0 accepted; message_ref="))
	assert.NotEqual(t, firstResponse, secondResponse)

	publishedMessages := submissionE2ESMTPMessages(t, sink)
	require.Len(t, publishedMessages, 2)
	firstTask, ok := publishedMessages[0].Message.(*events.SmtpEgressTask)
	require.True(t, ok)
	secondTask, ok := publishedMessages[1].Message.(*events.SmtpEgressTask)
	require.True(t, ok)
	assert.Equal(t, strings.TrimPrefix(firstResponse, "2.0.0 accepted; message_ref="), firstTask.GetMetadata().GetMessageRef())
	assert.Equal(t, strings.TrimPrefix(secondResponse, "2.0.0 accepted; message_ref="), secondTask.GetMetadata().GetMessageRef())
}

func TestSMTPSubmissionE2EReusesLogicalIdentityForClientMessageID(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()

	sink, address, cleanup := startDevelopmentSubmissionServer(t, options)
	defer cleanup()

	tpConn, _, closeConn := newSubmissionRawTLSClient(t, address, options)
	defer closeConn()
	authSubmissionRawClient(t, tpConn, options)

	message := fmt.Sprintf(
		"Date: %s\r\nFrom: sender@example.test\r\nTo: recipient@example.test\r\nMessage-ID: <stable-client-id@example.test>\r\nSubject: retry\r\n\r\nsame body\r\n",
		time.Now().UTC().Format(time.RFC1123Z),
	)

	smtpCommand(t, tpConn, 250, "MAIL FROM:<sender@example.test>")
	smtpCommand(t, tpConn, 250, "RCPT TO:<recipient@example.test>")
	firstResponse := writeSubmissionData(t, tpConn, message)

	smtpCommand(t, tpConn, 250, "MAIL FROM:<sender@example.test>")
	smtpCommand(t, tpConn, 250, "RCPT TO:<recipient@example.test>")
	secondResponse := writeSubmissionData(t, tpConn, message)

	assert.Equal(t, firstResponse, secondResponse)
	publishedMessages := submissionE2ESMTPMessages(t, sink)
	require.Len(t, publishedMessages, 2)
	firstTask, ok := publishedMessages[0].Message.(*events.SmtpEgressTask)
	require.True(t, ok)
	secondTask, ok := publishedMessages[1].Message.(*events.SmtpEgressTask)
	require.True(t, ok)
	assert.Equal(t, firstTask.GetMetadata().GetTaskId(), secondTask.GetMetadata().GetTaskId())
	assert.Equal(t, firstTask.GetMetadata().GetMessageRef(), secondTask.GetMetadata().GetMessageRef())
	assert.NotEqual(t, firstTask.GetPayload().GetSpoolKey(), secondTask.GetPayload().GetSpoolKey())
}

func TestSMTPSubmissionE2ERejectsDeliveryByBelowServerMinimum(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()

	_, address, cleanup := startDevelopmentSubmissionServer(t, options)
	defer cleanup()

	tpConn, extensions, closeConn := newSubmissionRawTLSClient(t, address, options)
	defer closeConn()

	_, hasDeliverBy := extensions["DELIVERBY"]
	assert.True(t, hasDeliverBy)

	authSubmissionRawClient(t, tpConn, options)
	message := smtpCommand(t, tpConn, 555, "MAIL FROM:<sender@example.test> BY=%d;R", deliveryByMinSeconds-1)
	assert.Contains(t, message, "BY time less than server minimum")
	smtpCommand(t, tpConn, 221, "QUIT")
}

func TestSMTPSubmissionE2ERejectsDSNMailParameters(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()

	_, address, cleanup := startDevelopmentSubmissionServer(t, options)
	defer cleanup()

	tpConn, extensions, closeConn := newSubmissionRawTLSClient(t, address, options)
	defer closeConn()

	_, hasDSN := extensions["DSN"]
	assert.False(t, hasDSN)

	message := smtpCommand(t, tpConn, 555, "MAIL FROM:<sender@example.test> RET=FULL")
	assert.Contains(t, message, "DSN not supported")
	smtpCommand(t, tpConn, 221, "QUIT")
}

func TestSMTPSubmissionE2EPreservesBindingAfterAuthenticatedEHLO(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()

	_, address, cleanup := startDevelopmentSubmissionServer(t, options)
	defer cleanup()

	tpConn, _, closeConn := newSubmissionRawTLSClient(t, address, options)
	defer closeConn()
	authSubmissionRawClient(t, tpConn, options)
	smtpCommand(t, tpConn, 250, "EHLO replacement.example.test")
	smtpCommand(t, tpConn, 250, "MAIL FROM:<sender@example.test>")
	smtpCommand(t, tpConn, 250, "RCPT TO:<recipient@example.test>")
	smtpCommand(t, tpConn, 221, "QUIT")
}

func TestSMTPSubmissionE2EPreEHLOConcurrencyRenewsAndReleases(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()
	controls := newMemorySourceAbuseControls(t, config.SMTPSubmissionSourceAbuse{
		Enabled:               true,
		SessionRatePerMinute:  6000,
		SessionBurst:          100,
		MaxConcurrentSessions: 1,
		ReservationTTLSeconds: 1,
	})

	_, address, cleanup := startDevelopmentSubmissionServerWithSourceAbuse(t, options, controls)
	defer cleanup()

	first := dialSubmissionConnection(t, address, 220)
	defer func() { _ = first.Close() }()
	time.Sleep(1500 * time.Millisecond)

	second := dialSubmissionConnection(t, address, 421)
	require.NoError(t, second.Close())
	require.NoError(t, first.Close())

	var replacement net.Conn
	require.Eventually(t, func() bool {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", address)
		if err != nil {
			return false
		}
		tp := textproto.NewConn(conn)
		_, _, err = tp.ReadResponse(220)
		if err != nil {
			_ = conn.Close()
			return false
		}
		replacement = conn
		return true
	}, 2*time.Second, 20*time.Millisecond)
	defer func() { _ = replacement.Close() }()

	blocked := dialSubmissionConnection(t, address, 421)
	require.NoError(t, blocked.Close())
}

func TestSMTPSubmissionE2EReturnsTemporaryAuthFailure(t *testing.T) {
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()
	controls := newMemorySourceAbuseControls(t, config.SMTPSubmissionSourceAbuse{
		Enabled:               true,
		SessionRatePerMinute:  6000,
		SessionBurst:          100,
		MaxConcurrentSessions: 10,
	})

	_, address, cleanup := startDevelopmentSubmissionServerWithSourceAbuse(t, options, controls)
	defer cleanup()
	tpConn, _, closeConn := newSubmissionRawTLSClient(t, address, options)
	defer closeConn()
	require.NoError(t, controls.authLocks.Lock(context.Background(), sourceAbuseKey("127.0.0.1", "auth_lock"), time.Minute))

	initialResponse := base64.StdEncoding.EncodeToString([]byte("\x00" + options.Username + "\x00" + options.Password))
	message := smtpCommand(t, tpConn, 454, "AUTH PLAIN %s", initialResponse)
	assert.Contains(t, message, "4.7.0 temporary authentication failure")
	smtpCommand(t, tpConn, 221, "QUIT")
}

func startDevelopmentSubmissionServer(t *testing.T, opts DevelopmentOptions) (*developmentSink, string, func()) {
	t.Helper()
	return startDevelopmentSubmissionServerWithSourceAbuse(t, opts, nil)
}

func startDevelopmentSubmissionServerWithSourceAbuse(t *testing.T, opts DevelopmentOptions, sourceAbuse *sourceAbuseControls) (*developmentSink, string, func()) {
	t.Helper()
	server := startDevelopmentSubmission(t, opts, sourceAbuse)
	return server.sink, server.address, server.cleanup
}

// e2eServer is a running development submission server, and the spool it accepts into.
type e2eServer struct {
	sink    *developmentSink
	stored  *spooltest.Spool
	address string
	// https is the HTTPS submission endpoint of the same service, served in memory.
	https   *pipeListener
	cleanup func()
}

func startDevelopmentSubmission(t *testing.T, opts DevelopmentOptions, sourceAbuse *sourceAbuseControls) e2eServer {
	t.Helper()
	return startDevelopmentSubmissionBehindProxy(t, opts, sourceAbuse, nil)
}

// startDevelopmentSubmissionBehindProxy starts the development server with the PROXY protocol
// trusted from trustedProxies; none leaves it off.
func startDevelopmentSubmissionBehindProxy(t *testing.T, opts DevelopmentOptions, sourceAbuse *sourceAbuseControls, trustedProxies []string) e2eServer {
	t.Helper()

	resolved, err := ResolveDevelopmentOptions(opts)
	require.NoError(t, err)

	sink, err := newDevelopmentSink(resolved.OutputDir)
	require.NoError(t, err)

	passwordHash, err := credentials.Hash(resolved.Password)
	require.NoError(t, err)

	queryStore := newDevelopmentQueryStore(resolved, passwordHash)
	tlsConfig, err := newDevelopmentTLSConfig(resolved.Domain)
	require.NoError(t, err)
	egressPublisher, stored := testEgressPublisher(t, sink, queryStore)

	service, err := newService(serviceParts{
		logger: slog.New(slog.DiscardHandler).With("component", "smtp_submission"),
		listenerCfg: config.SMTPSubmission{
			Domain: resolved.Domain, Addr: resolved.Addr,
			ProxyProtocol: config.SMTPSubmissionProxyProtocol{TrustedProxies: trustedProxies},
		},
		tlsConfig:       tlsConfig,
		auth:            testAuthVerifier(t, queryStore),
		scratch:         scratchSpace{dir: filepath.Join(resolved.OutputDir, "scratch")},
		rules:           queryStore,
		egressPublisher: egressPublisher,
		sourceAbuse:     sourceAbuse,
		tracer:          otel.Tracer("smtp-submission-e2e"),
		scripts:         routingtest.Script(t, listenerType, developmentRoutingScript, developmentRoutingPools()),
	})
	require.NoError(t, err)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	httpsListener := newPipeListener()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- service.serveBoth(ctx, listener, httpsListener)
	}()

	cleanup := func() {
		cancel()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		err := service.server.Shutdown(shutdownCtx)
		if err != nil && !errors.Is(err, ravenserver.ErrServerClosed) {
			t.Errorf("shutdown smtp submission server: %v", err)
		}
		serveErr := <-errCh
		if serveErr != nil && !errors.Is(serveErr, ravenserver.ErrServerClosed) {
			t.Errorf("serve smtp submission server: %v", serveErr)
		}
		if err := service.Close(); err != nil {
			t.Errorf("close smtp submission service: %v", err)
		}
	}

	return e2eServer{
		sink: sink, stored: stored, cleanup: cleanup,
		address: listener.Addr().String(), https: httpsListener,
	}
}

func dialSubmissionConnection(t *testing.T, address string, expectedCode int) net.Conn {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", address)
	require.NoError(t, err)
	tpConn := textproto.NewConn(conn)
	readSMTPResponse(t, tpConn, expectedCode)
	return conn
}

func submissionE2ESMTPMessages(t *testing.T, sink *developmentSink) []developmentPublishedMessage {
	t.Helper()
	sink.mu.Lock()
	defer sink.mu.Unlock()

	out := make([]developmentPublishedMessage, 0, len(sink.tasks))
	for _, task := range sink.tasks {
		if _, ok := task.Message.(*events.SmtpEgressTask); ok {
			out = append(out, task)
		}
	}
	return out
}

func newSubmissionSMTPClient(t *testing.T, address string, opts DevelopmentOptions) *smtp.Client {
	t.Helper()

	host, _, err := net.SplitHostPort(address)
	require.NoError(t, err)

	client, err := smtp.Dial(address)
	require.NoError(t, err)

	supportsTLS, _ := client.Extension("STARTTLS")
	require.True(t, supportsTLS)
	require.NoError(t, client.StartTLS(&tls.Config{ServerName: opts.Domain, InsecureSkipVerify: true}))
	supportsRequireTLS, _ := client.Extension("REQUIRETLS")
	require.True(t, supportsRequireTLS)
	supportsDSN, _ := client.Extension("DSN")
	require.False(t, supportsDSN)
	require.NoError(t, client.Auth(smtp.PlainAuth("", opts.Username, opts.Password, host)))

	return client
}

func newSubmissionRawTLSClient(t *testing.T, address string, opts DevelopmentOptions) (*textproto.Conn, map[string]string, func()) {
	t.Helper()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", address)
	require.NoError(t, err)

	tpConn := textproto.NewConn(conn)
	readSMTPResponse(t, tpConn, 220)
	preTLSMsg := smtpCommand(t, tpConn, 250, "EHLO localhost")
	preTLSExtensions := parseSubmissionExtensions(preTLSMsg)
	_, hasSTARTTLS := preTLSExtensions["STARTTLS"]
	require.True(t, hasSTARTTLS)

	smtpCommand(t, tpConn, 220, "STARTTLS")
	tlsConn := tls.Client(conn, &tls.Config{ServerName: opts.Domain, InsecureSkipVerify: true})
	require.NoError(t, tlsConn.HandshakeContext(t.Context()))
	tpConn = textproto.NewConn(tlsConn)

	postTLSMsg := smtpCommand(t, tpConn, 250, "EHLO localhost")
	return tpConn, parseSubmissionExtensions(postTLSMsg), func() {
		_ = tpConn.Close()
	}
}

func authSubmissionRawClient(t *testing.T, tpConn *textproto.Conn, opts DevelopmentOptions) {
	t.Helper()

	initialResponse := base64.StdEncoding.EncodeToString([]byte("\x00" + opts.Username + "\x00" + opts.Password))
	smtpCommand(t, tpConn, 235, "AUTH PLAIN %s", initialResponse)
}

func writeSubmissionData(t *testing.T, tpConn *textproto.Conn, message string) string {
	t.Helper()

	smtpCommand(t, tpConn, 354, "DATA")
	writer := tpConn.DotWriter()
	_, err := io.WriteString(writer, message)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return readSMTPResponse(t, tpConn, 250)
}

func writeSubmissionBDATChunk(t *testing.T, tpConn *textproto.Conn, chunk string, last bool) string {
	t.Helper()

	command := fmt.Sprintf("BDAT %d", len(chunk))
	if last {
		command += " LAST"
	}
	require.NoError(t, tpConn.PrintfLine("%s", command))
	_, err := tpConn.W.WriteString(chunk)
	require.NoError(t, err)
	require.NoError(t, tpConn.W.Flush())
	return readSMTPResponse(t, tpConn, 250)
}

func smtpCommand(t *testing.T, tpConn *textproto.Conn, expectedCode int, format string, args ...any) string {
	t.Helper()

	require.NoError(t, tpConn.PrintfLine(format, args...))
	return readSMTPResponse(t, tpConn, expectedCode)
}

func readSMTPResponse(t *testing.T, tpConn *textproto.Conn, expectedCode int) string {
	t.Helper()

	_, message, err := tpConn.ReadResponse(expectedCode)
	require.NoError(t, err)
	return message
}

func parseSubmissionExtensions(message string) map[string]string {
	lines := strings.Split(message, "\n")
	extensions := make(map[string]string, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, value, found := strings.Cut(line, " ")
		key = strings.ToUpper(strings.TrimSpace(key))
		if key == "" {
			continue
		}
		if !found {
			extensions[key] = ""
			continue
		}
		extensions[key] = strings.TrimSpace(value)
	}
	return extensions
}
