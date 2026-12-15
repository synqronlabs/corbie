// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
)

// httpsResult is an HTTPS submission's status, headers, and decoded JSON body.
type httpsResult struct {
	status int
	header http.Header
	body   map[string]any
}

func postHTTPSMessage(t *testing.T, endpoint *pipeListener, opts DevelopmentOptions, query url.Values, message io.Reader, mutate func(*http.Request)) httpsResult {
	t.Helper()
	target := url.URL{Scheme: "https", Host: "submission.example.test", Path: messagesPath, RawQuery: query.Encode()}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target.String(), message)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "message/rfc822")
	req.SetBasicAuth(opts.Username, opts.Password)
	if mutate != nil {
		mutate(req)
	}
	resp, err := httpsTestClient(endpoint).Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var body map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	return httpsResult{status: resp.StatusCode, header: resp.Header, body: body}
}

// httpsTestClient reaches the endpoint over in-memory connections that report a loopback client
// address, so the tests open no socket.
func httpsTestClient(endpoint *pipeListener) *http.Client {
	client := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000}
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
			ForceAttemptHTTP2: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return endpoint.dial(ctx, client)
			},
		},
	}
}

func envelope(from string, to ...string) url.Values {
	return url.Values{"from": {from}, "to": to}
}

func lfMessage(subject, extraHeaders, body string) string {
	return fmt.Sprintf("Date: %s\nFrom: sender@example.test\nTo: recipient@example.test\nSubject: %s\n%s\n%s\n",
		time.Now().UTC().Format(time.RFC1123Z), subject, extraHeaders, body)
}

func startHTTPSDevelopment(t *testing.T, sourceAbuse *sourceAbuseControls) (e2eServer, DevelopmentOptions) {
	t.Helper()
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()
	server := startDevelopmentSubmission(t, options, sourceAbuse)
	t.Cleanup(server.cleanup)
	return server, options
}

func TestHTTPSSubmissionAcceptsRawMessage(t *testing.T) {
	server, options := startHTTPSDevelopment(t, nil)

	result := postHTTPSMessage(t, server.https, options, envelope("sender@example.test", "recipient@example.test"),
		strings.NewReader(lfMessage("HTTPS accept", "", "hello over https")), nil)

	require.Equal(t, http.StatusAccepted, result.status, result.body)
	assert.NotEmpty(t, result.body["message_ref"])
	published := submissionE2ESMTPMessages(t, server.sink)
	require.Len(t, published, 1)
	task, ok := published[0].Message.(*events.SmtpEgressTask)
	require.True(t, ok)
	assert.Equal(t, "sender@example.test", task.GetPayload().GetEnvelope().GetMailFrom())
	require.Len(t, task.GetPayload().GetEnvelope().GetRcptTo(), 1)
	assert.Equal(t, "recipient@example.test", task.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress())

	stored, ok := server.stored.Get(task.GetPayload().GetSpoolKey())
	require.True(t, ok)
	// A message sent with bare LF line endings is stored with CRLF, as SMTP requires.
	assert.Contains(t, string(stored), "hello over https\r\n")
	assert.Contains(t, string(stored), "Received: from [127.0.0.1] (127.0.0.1)")
}

func TestHTTPSSubmissionRefusals(t *testing.T) {
	server, options := startHTTPSDevelopment(t, nil)
	message := lfMessage("HTTPS refusal", "", "body")
	tests := []struct {
		name     string
		query    url.Values
		message  string
		mutate   func(*http.Request)
		status   int
		code     string
		smtpCode float64
	}{
		{
			name: "missing credentials", query: envelope("sender@example.test", "recipient@example.test"), message: message,
			mutate: func(r *http.Request) { r.Header.Del("Authorization") },
			status: http.StatusUnauthorized, code: "authentication_required",
		},
		{
			name: "wrong password", query: envelope("sender@example.test", "recipient@example.test"), message: message,
			mutate: func(r *http.Request) { r.SetBasicAuth(options.Username, "not-the-password") },
			status: http.StatusUnauthorized, code: "authentication_failed", smtpCode: 535,
		},
		{
			name: "wrong media type", query: envelope("sender@example.test", "recipient@example.test"), message: message,
			mutate: func(r *http.Request) { r.Header.Set("Content-Type", "application/json") },
			status: http.StatusUnsupportedMediaType, code: "unsupported_media_type",
		},
		{
			name: "no recipient", query: url.Values{"from": {"sender@example.test"}}, message: message,
			status: http.StatusBadRequest, code: "invalid_envelope",
		},
		{
			name: "no sender parameter", query: url.Values{"to": {"recipient@example.test"}}, message: message,
			status: http.StatusBadRequest, code: "invalid_envelope",
		},
		{
			name: "command injection", query: envelope("sender@example.test", "recipient@example.test>\r\nRSET"), message: message,
			status: http.StatusBadRequest, code: "invalid_envelope",
		},
		{
			name: "sender domain not granted", query: envelope("sender@not-granted.test", "recipient@example.test"), message: message,
			status: http.StatusForbidden, code: "not_permitted", smtpCode: 550,
		},
		{
			name: "routing script rejects", query: envelope("sender@example.test", "recipient@example.test"),
			message: lfMessage("HTTPS reject", "X-Dev-Route: reject\n", "rejected"),
			// The development rule refuses with 554 5.7.1, a policy refusal.
			status: http.StatusForbidden, code: "not_permitted", smtpCode: 554,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := postHTTPSMessage(t, server.https, options, tt.query, strings.NewReader(tt.message), tt.mutate)
			assert.Equal(t, tt.status, result.status, result.body)
			assert.Equal(t, tt.code, result.body["code"])
			if tt.smtpCode == 0 {
				assert.NotContains(t, result.body, "smtp")
				return
			}
			reply, ok := result.body["smtp"].(map[string]any)
			require.True(t, ok, result.body)
			assert.Equal(t, tt.smtpCode, reply["code"])
		})
	}
	assert.Empty(t, submissionE2ESMTPMessages(t, server.sink))
}

func TestHTTPSSubmissionRateLimitedSourceIsRetryable(t *testing.T) {
	controls := newMemorySourceAbuseControls(t, config.SMTPSubmissionSourceAbuse{
		Enabled: true, SessionRatePerMinute: 6000, SessionBurst: 100, MaxConcurrentSessions: 10,
	})
	server, options := startHTTPSDevelopment(t, controls)
	require.NoError(t, controls.authLocks.Lock(context.Background(), sourceAbuseKey("127.0.0.1", "auth_lock"), time.Minute))

	result := postHTTPSMessage(t, server.https, options, envelope("sender@example.test", "recipient@example.test"),
		strings.NewReader(lfMessage("HTTPS locked", "", "body")), nil)

	assert.Equal(t, http.StatusTooManyRequests, result.status, result.body)
	assert.Equal(t, "60", result.header.Get("Retry-After"))
	assert.Empty(t, submissionE2ESMTPMessages(t, server.sink))
}

// failingReader yields a prefix and then fails, like a client that disconnects mid-upload.
type failingReader struct {
	prefix io.Reader
}

func (r failingReader) Read(p []byte) (int, error) {
	n, err := r.prefix.Read(p)
	if errors.Is(err, io.EOF) {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func TestSendDataNeverEndsDataWhenTheBodyFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		serverConn, clientConn := net.Pipe()
		t.Cleanup(func() { _ = clientConn.Close() })
		received := make(chan string, 1)
		go func() {
			defer func() { _ = serverConn.Close() }()
			reader := bufio.NewReader(serverConn)
			line, _ := reader.ReadString('\n')
			if line != "DATA\r\n" {
				received <- "unexpected command " + line
				return
			}
			_, _ = io.WriteString(serverConn, "354 go ahead\r\n")
			rest, _ := io.ReadAll(reader)
			received <- string(rest)
		}()

		text := textproto.NewConn(clientConn)
		// Larger than the write buffer, so part of the body does reach the server.
		partial := "Subject: x\r\n\r\n" + strings.Repeat("partial\r\n", 8192)
		_, err := sendData(text, failingReader{prefix: strings.NewReader(partial)})
		require.ErrorIs(t, err, errBodyRead)
		require.NoError(t, clientConn.Close())

		data := <-received
		assert.Contains(t, data, "partial")
		assert.NotContains(t, data, "\r\n.\r\n", "a failed body must never be terminated")
	})
}

func TestProblemForReply(t *testing.T) {
	tests := []struct {
		reply  smtpReply
		status int
		retry  bool
	}{
		{smtpReply{code: 535, enhanced: "5.7.8"}, http.StatusUnauthorized, false},
		{smtpReply{code: 454, enhanced: "4.7.0"}, http.StatusTooManyRequests, true},
		{smtpReply{code: 451, enhanced: "4.7.0"}, http.StatusTooManyRequests, true},
		{smtpReply{code: 421, enhanced: "4.3.2"}, http.StatusServiceUnavailable, true},
		{smtpReply{code: 451, enhanced: "4.7.1"}, http.StatusServiceUnavailable, true},
		{smtpReply{code: 552, enhanced: "5.3.4"}, http.StatusRequestEntityTooLarge, false},
		{smtpReply{code: 552, enhanced: "5.5.3"}, http.StatusUnprocessableEntity, false},
		{smtpReply{code: 550, enhanced: "5.7.1"}, http.StatusForbidden, false},
		{smtpReply{code: 550, enhanced: "5.6.0"}, http.StatusUnprocessableEntity, false},
	}
	for _, tt := range tests {
		problem := problemForReply(tt.reply)
		assert.Equal(t, tt.status, problem.status, "%d %s", tt.reply.code, tt.reply.enhanced)
		assert.Equal(t, tt.retry, problem.retry, "%d %s", tt.reply.code, tt.reply.enhanced)
	}
}

func TestNewSMTPReplySplitsEnhancedCode(t *testing.T) {
	reply := newSMTPReply(250, "2.0.0 OK message_ref=abc\nsecond line")
	assert.Equal(t, "2.0.0", reply.enhanced)
	assert.Equal(t, "OK message_ref=abc", reply.message)
	assert.Equal(t, "abc", messageRefFromReply(reply.message))

	plain := newSMTPReply(554, "development reject rule triggered")
	assert.Empty(t, plain.enhanced)
	assert.Equal(t, "development reject rule triggered", plain.message)
}

// selfSigned is a certificate for host, as a development or rotated submission certificate is.
func selfSigned(t *testing.T, host string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: host},
		DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

// handshake runs a TLS handshake between server and client over an in-memory pipe, inside a
// synctest bubble. net.Pipe is unbuffered, so a side that fails verification can block writing its
// alert while the other is still writing; the deadline ends that at once on the bubble's clock.
// The bubble's clock starts in 2000, so the client verifies at the real time instead.
func handshake(t *testing.T, server, client *tls.Config) error {
	t.Helper()
	now := time.Now()
	client = client.Clone()
	client.Time = func() time.Time { return now }
	var err error
	synctest.Test(t, func(t *testing.T) {
		serverConn, clientConn := net.Pipe()
		deadline := time.Now().Add(10 * time.Second)
		require.NoError(t, serverConn.SetDeadline(deadline))
		require.NoError(t, clientConn.SetDeadline(deadline))
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { _ = serverConn.Close() }()
			_ = tls.Server(serverConn, server).HandshakeContext(t.Context())
		}()
		err = tls.Client(clientConn, client).HandshakeContext(t.Context())
		_ = clientConn.Close()
		<-done
	})
	return err
}

func TestPipeClientTLSTrustsOnlyTheServersCurrentCertificate(t *testing.T) {
	current := selfSigned(t, "smtp.example.test")
	var presented atomic.Pointer[tls.Certificate]
	presented.Store(&current)
	server := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		return presented.Load(), nil
	}}

	client, err := pipeClientTLS(server, "smtp.example.test")
	require.NoError(t, err)
	require.NoError(t, handshake(t, server, client), "the server's own certificate verifies")

	other := selfSigned(t, "smtp.example.test")
	impostor := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{other}}
	require.Error(t, handshake(t, impostor, client), "any other certificate is refused, even for the same name")

	presented.Store(&other)
	rotated, err := pipeClientTLS(server, "smtp.example.test")
	require.NoError(t, err)
	require.NoError(t, handshake(t, server, rotated), "a rotated certificate is trusted from the next session")
}

func TestPipeClientTLSUsesANameTheCertificateCovers(t *testing.T) {
	certificate := selfSigned(t, "smtp.example.test")
	server := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}}
	client, err := pipeClientTLS(server, "mail.other.test")
	require.NoError(t, err)
	assert.Equal(t, "smtp.example.test", client.ServerName)
	require.NoError(t, handshake(t, server, client))
}

// bubbleEndpoint serves an HTTPS endpoint, with no SMTP server behind it, on an in-memory listener
// inside the caller's synctest bubble, and reports when serve returns.
func bubbleEndpoint(t *testing.T, certificate tls.Certificate) (*pipeListener, context.CancelFunc, <-chan error) {
	t.Helper()
	endpoint := newHTTPSEndpoint(slog.New(slog.DiscardHandler), "submit.example.test",
		&tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}})
	listener := newPipeListener()
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- endpoint.serve(ctx, listener) }()
	return listener, cancel, served
}

func TestHTTPSServeWaitsForInFlightSubmissions(t *testing.T) {
	certificate := selfSigned(t, "submit.example.test")
	synctest.Test(t, func(t *testing.T) {
		listener, stop, served := bubbleEndpoint(t, certificate)
		// Nothing accepts the relay, so the submission stays in flight until it is cut off.
		go func() {
			_ = postHTTPSMessageNoCheck(t.Context(), listener, envelope("sender@example.test", "recipient@example.test"))
		}()
		synctest.Wait()

		stop()
		synctest.Wait()
		select {
		case err := <-served:
			t.Fatalf("serve returned while a submission was in flight: %v", err)
		default:
		}

		time.Sleep(httpsShutdownTimeout)
		synctest.Wait()
		select {
		case err := <-served:
			require.NoError(t, err)
		default:
			t.Fatal("serve did not return once the drain deadline closed the remaining connections")
		}
	})
}

// postHTTPSMessageNoCheck sends a submission and returns its error, for a request a test expects
// to be cut off.
func postHTTPSMessageNoCheck(ctx context.Context, endpoint *pipeListener, query url.Values) error {
	target := url.URL{Scheme: "https", Host: "submission.example.test", Path: messagesPath, RawQuery: query.Encode()}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), strings.NewReader(lfMessage("in flight", "", "body")))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "message/rfc822")
	req.SetBasicAuth("user", "password")
	resp, err := httpsTestClient(endpoint).Do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func TestHTTPSRefusalBoundsTheDrainOfAStalledBody(t *testing.T) {
	certificate := selfSigned(t, "submit.example.test")
	synctest.Test(t, func(t *testing.T) {
		listener, stop, served := bubbleEndpoint(t, certificate)
		defer func() { stop(); assert.NoError(t, <-served) }()
		raw, err := listener.dial(t.Context(), &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000})
		require.NoError(t, err)
		conn := tls.Client(raw, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
		defer func() { _ = conn.Close() }()

		// No credentials, and a body that is announced but never sent.
		_, err = io.WriteString(conn, "POST "+messagesPath+" HTTP/1.1\r\nHost: submission.example.test\r\n"+
			"Content-Type: message/rfc822\r\nContent-Length: 100\r\n\r\n")
		require.NoError(t, err)
		reader := bufio.NewReader(conn)
		resp, err := http.ReadResponse(reader, nil)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		_, _ = io.Copy(io.Discard, resp.Body)

		// The server gives up on the unsent body after the drain bound and closes the connection.
		_, err = reader.ReadByte()
		require.ErrorIs(t, err, io.EOF)
	})
}
