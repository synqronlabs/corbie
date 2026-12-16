// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/pires/go-proxyproto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
)

// loopbackProxies trusts the loopback addresses the tests connect from.
var loopbackProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}

// writeProxyHeader sends the PROXY header a proxy would send for a client at source.
func writeProxyHeader(t *testing.T, conn net.Conn, version byte, source string) {
	t.Helper()
	client := net.TCPAddrFromAddrPort(netip.MustParseAddrPort(source))
	server := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 587}
	_, err := proxyproto.HeaderProxyFromAddrs(version, client, server).WriteTo(conn)
	require.NoError(t, err)
}

// proxyListener listens on loopback behind the PROXY protocol, trusting trusted.
func proxyListener(t *testing.T, trusted []netip.Prefix) net.Listener {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	wrapped := withProxyProtocol(listener, trusted)
	t.Cleanup(func() { _ = wrapped.Close() })
	return wrapped
}

func acceptAsync(listener net.Listener) <-chan net.Conn {
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- conn
	}()
	return accepted
}

func dialLoopback(t *testing.T, listener net.Listener) net.Conn {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", listener.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestProxyProtocolTrustedSourceWithHeaderIsTheClient(t *testing.T) {
	for _, version := range []byte{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			listener := proxyListener(t, loopbackProxies)
			accepted := acceptAsync(listener)
			client := dialLoopback(t, listener)
			writeProxyHeader(t, client, version, "203.0.113.7:50000")

			conn := <-accepted
			require.NotNil(t, conn)
			defer func() { _ = conn.Close() }()
			assert.Equal(t, "203.0.113.7:50000", conn.RemoteAddr().String())
		})
	}
}

func TestProxyProtocolTrustedSourceWithoutHeaderIsNotServed(t *testing.T) {
	listener := proxyListener(t, loopbackProxies)
	accepted := acceptAsync(listener)
	client := dialLoopback(t, listener)
	_, err := io.WriteString(client, "EHLO client.example.test\r\n")
	require.NoError(t, err)

	requireClosedUnaccepted(t, client, accepted)
}

// A trusted proxy that connects and sends nothing, such as a load balancer's health check, does not
// hold up the connections behind it.
func TestProxyProtocolSilentConnectionDoesNotBlockAccept(t *testing.T) {
	listener := proxyListener(t, loopbackProxies)
	silent := dialLoopback(t, listener)
	defer func() { _ = silent.Close() }()
	accepted := acceptAsync(listener)
	client := dialLoopback(t, listener)
	writeProxyHeader(t, client, 2, "203.0.113.7:50000")

	select {
	case conn := <-accepted:
		require.NotNil(t, conn)
		defer func() { _ = conn.Close() }()
		assert.Equal(t, "203.0.113.7:50000", conn.RemoteAddr().String())
	case <-time.After(proxyHeaderTimeout / 2):
		t.Fatal("a silent connection held up the next one")
	}
}

func TestProxyProtocolListenerReportsClose(t *testing.T) {
	listener := proxyListener(t, loopbackProxies)
	accepted := acceptAsync(listener)
	require.NoError(t, listener.Close())
	_, ok := <-accepted
	assert.False(t, ok, "Accept returns an error once the listener is closed")
	_, err := listener.Accept()
	assert.ErrorIs(t, err, net.ErrClosed)
}

func TestProxyProtocolUntrustedSourceIsClosedEvenWithAHeader(t *testing.T) {
	listener := proxyListener(t, []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")})
	accepted := acceptAsync(listener)
	client := dialLoopback(t, listener)
	writeProxyHeader(t, client, 2, "203.0.113.7:50000")

	requireClosedUnaccepted(t, client, accepted)
}

// requireClosedUnaccepted requires the listener to close client's connection without handing it out.
func requireClosedUnaccepted(t *testing.T, client net.Conn, accepted <-chan net.Conn) {
	t.Helper()
	require.NoError(t, client.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err := client.Read(make([]byte, 1))
	var timeout net.Error
	require.Error(t, err, "the listener closes the connection")
	require.False(t, errors.As(err, &timeout) && timeout.Timeout(), "the connection was left open: %v", err)
	select {
	case conn := <-accepted:
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatal("the connection was accepted")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestTrustedProxyPolicy(t *testing.T) {
	policy := trustedProxyPolicy([]netip.Prefix{netip.MustParsePrefix("10.42.0.0/16")})
	tests := []struct {
		upstream net.Addr
		want     proxyproto.Policy
	}{
		{upstream: &net.TCPAddr{IP: net.ParseIP("10.42.3.4"), Port: 1}, want: proxyproto.REQUIRE},
		{upstream: &net.TCPAddr{IP: net.ParseIP("::ffff:10.42.3.4"), Port: 1}, want: proxyproto.REQUIRE},
		{upstream: &net.TCPAddr{IP: net.ParseIP("10.43.0.1"), Port: 1}, want: proxyproto.REJECT},
		{upstream: pipeAddr{}, want: proxyproto.REJECT},
	}
	for _, test := range tests {
		got, err := policy(proxyproto.ConnPolicyOptions{Upstream: test.upstream})
		assert.Equal(t, test.want, got, test.upstream)
		if test.want == proxyproto.REJECT {
			assert.ErrorIs(t, err, proxyproto.ErrInvalidUpstream, test.upstream)
		} else {
			assert.NoError(t, err, test.upstream)
		}
	}
}

func TestWithProxyProtocolLeavesListenerWithoutTrustedProxies(t *testing.T) {
	listener := newPipeListener()
	assert.Same(t, net.Listener(listener), withProxyProtocol(listener, nil))
}

func proxiedDevelopmentOptions(t *testing.T) DevelopmentOptions {
	t.Helper()
	options := DefaultDevelopmentOptions()
	options.OutputDir = t.TempDir()
	return options
}

// lockedSourceControls locks out source and nothing else.
func lockedSourceControls(t *testing.T, source string) *sourceAbuseControls {
	t.Helper()
	controls := newMemorySourceAbuseControls(t, config.SMTPSubmissionSourceAbuse{
		Enabled: true, SessionRatePerMinute: 6000, SessionBurst: 100, MaxConcurrentSessions: 10,
	})
	require.NoError(t, controls.authLocks.Lock(context.Background(), sourceAbuseKey(source, "auth_lock"), time.Minute))
	return controls
}

func TestSMTPSubmissionBehindProxyAdmitsByTheHeaderAddress(t *testing.T) {
	controls := lockedSourceControls(t, "203.0.113.10")
	server := startDevelopmentSubmissionBehindProxy(t, proxiedDevelopmentOptions(t), controls, []string{"127.0.0.0/8"})
	t.Cleanup(server.cleanup)

	greeting := func(source string) (int, error) {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", server.address)
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		if source != "" {
			writeProxyHeader(t, conn, 2, source)
		} else {
			_, err = io.WriteString(conn, "EHLO client.example.test\r\n")
			require.NoError(t, err)
		}
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
		code, _, err := textproto.NewConn(conn).ReadResponse(0)
		return code, err
	}

	code, err := greeting("203.0.113.10:50000")
	require.NoError(t, err)
	assert.Equal(t, 421, code, "the header's address is locked out")
	code, err = greeting("203.0.113.11:50000")
	require.NoError(t, err)
	assert.Equal(t, 220, code, "only the header's address is locked out, not the proxy's")
	_, err = greeting("")
	var timeout net.Error
	require.Error(t, err, "a trusted proxy's connection without a header is closed")
	assert.False(t, errors.As(err, &timeout) && timeout.Timeout(), "the connection was left open: %v", err)
}

// proxiedHTTPSClient reaches the endpoint as a proxy at loopback would, announcing source.
func proxiedHTTPSClient(endpoint *pipeListener, source string) *http.Client {
	proxy := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000}
	client := net.TCPAddrFromAddrPort(netip.MustParseAddrPort(source))
	header := proxyproto.HeaderProxyFromAddrs(1, client, &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 443})
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				conn, err := endpoint.dial(ctx, proxy)
				if err != nil {
					return nil, err
				}
				if _, err := header.WriteTo(conn); err != nil {
					_ = conn.Close()
					return nil, err
				}
				return conn, nil
			},
		},
	}
}

func TestHTTPSSubmissionBehindProxyUsesTheHeaderAddress(t *testing.T) {
	controls := lockedSourceControls(t, "203.0.113.10")
	options := proxiedDevelopmentOptions(t)
	server := startDevelopmentSubmissionBehindProxy(t, options, controls, []string{"127.0.0.0/8"})
	t.Cleanup(server.cleanup)

	post := func(source string) int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
			"https://submission.example.test"+messagesPath+"?"+envelope("sender@example.test", "recipient@example.test").Encode(),
			strings.NewReader(lfMessage("HTTPS behind a proxy", "", "body")))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "message/rfc822")
		req.SetBasicAuth(options.Username, options.Password)
		resp, err := proxiedHTTPSClient(server.https, source).Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}

	assert.Equal(t, http.StatusTooManyRequests, post("203.0.113.10:50000"), "the header's address is locked out")
	require.Equal(t, http.StatusAccepted, post("203.0.113.11:50000"))

	published := submissionE2ESMTPMessages(t, server.sink)
	require.Len(t, published, 1)
	task, ok := published[0].Message.(*events.SmtpEgressTask)
	require.True(t, ok)
	stored, ok := server.stored.Get(task.GetPayload().GetSpoolKey())
	require.True(t, ok)
	assert.Contains(t, string(stored), "Received: from [203.0.113.11] (203.0.113.11)")
}

func TestHTTPSSubmissionBehindProxyRefusesAConnectionWithoutHeader(t *testing.T) {
	server := startDevelopmentSubmissionBehindProxy(t, proxiedDevelopmentOptions(t), nil, []string{"127.0.0.0/8"})
	t.Cleanup(server.cleanup)

	conn, err := server.https.dial(t.Context(), &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000})
	require.NoError(t, err)
	client := tls.Client(conn, &tls.Config{InsecureSkipVerify: true})
	defer func() { _ = client.Close() }()
	assert.Error(t, client.HandshakeContext(t.Context()), "the endpoint closes the connection instead of answering it")
}
