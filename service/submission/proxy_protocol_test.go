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
	"testing/synctest"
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

// testProxy is the address the in-memory listener tests connect from.
var testProxy = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000}

// testClient is the client address the in-memory listener tests' proxy announces.
const testClient = "203.0.113.7:50000"

// proxyHeaderBytes is the PROXY header a proxy sends for testClient.
func proxyHeaderBytes(t *testing.T, version byte) []byte {
	t.Helper()
	client := net.TCPAddrFromAddrPort(netip.MustParseAddrPort(testClient))
	header, err := proxyproto.HeaderProxyFromAddrs(version, client, &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 587}).Format()
	require.NoError(t, err)
	return header
}

// pipeProxyListener is an in-memory listener behind the PROXY protocol, so the listener tests can
// run in a synctest bubble.
func pipeProxyListener(trusted []netip.Prefix, maxPending int) (*pipeListener, *proxyProtocolListener) {
	pipe := newPipeListener()
	return pipe, newProxyProtocolListener(pipe, trusted, maxPending)
}

// dialProxy connects to pipe from remote and sends data, if any, without waiting for it to be read.
func dialProxy(t *testing.T, pipe *pipeListener, remote net.Addr, data []byte) net.Conn {
	t.Helper()
	client, err := pipe.dial(t.Context(), remote)
	require.NoError(t, err)
	if len(data) > 0 {
		go func() { _, _ = client.Write(data) }()
	}
	return client
}

// acceptAsync accepts one connection; the channel is closed without one if Accept fails.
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

// requireClosedNow requires the listener to have closed client's connection without time passing.
func requireClosedNow(t *testing.T, client net.Conn) {
	t.Helper()
	start := time.Now()
	_, err := client.Read(make([]byte, 1))
	require.ErrorIs(t, err, io.EOF)
	assert.Zero(t, time.Since(start), "the connection was closed at once, not timed out")
}

func requireNothingAccepted(t *testing.T, accepted <-chan net.Conn) {
	t.Helper()
	synctest.Wait()
	select {
	case conn := <-accepted:
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatal("the connection was handed out")
	default:
	}
}

func TestProxyProtocolTrustedSourceWithHeaderIsTheClient(t *testing.T) {
	for _, version := range []byte{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pipe, listener := pipeProxyListener(loopbackProxies, maxPendingProxyConns)
				defer func() { _ = listener.Close() }()
				client := dialProxy(t, pipe, testProxy, proxyHeaderBytes(t, version))
				defer func() { _ = client.Close() }()

				conn, err := listener.Accept()
				require.NoError(t, err)
				defer func() { _ = conn.Close() }()
				assert.Equal(t, testClient, conn.RemoteAddr().String())
			})
		})
	}
}

// A LOCAL header is a proxy's own health check: it is served with the proxy's address.
func TestProxyProtocolLocalHeaderKeepsTheProxyAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pipe, listener := pipeProxyListener(loopbackProxies, maxPendingProxyConns)
		defer func() { _ = listener.Close() }()
		header, err := (&proxyproto.Header{Version: 2, Command: proxyproto.LOCAL}).Format()
		require.NoError(t, err)
		client := dialProxy(t, pipe, testProxy, header)
		defer func() { _ = client.Close() }()

		conn, err := listener.Accept()
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		assert.Equal(t, testProxy.String(), conn.RemoteAddr().String())
	})
}

func TestProxyProtocolConnectionsThatNameNoClientAreClosed(t *testing.T) {
	unix, err := (&proxyproto.Header{
		Version: 2, Command: proxyproto.PROXY, TransportProtocol: proxyproto.UnixStream,
		SourceAddr:      &net.UnixAddr{Net: "unix", Name: "/run/client.sock"},
		DestinationAddr: &net.UnixAddr{Net: "unix", Name: "/run/submission.sock"},
	}).Format()
	require.NoError(t, err)
	tests := []struct {
		name   string
		remote net.Addr
		data   []byte
	}{
		{name: "trusted source without a header", remote: testProxy, data: []byte("EHLO client.example.test\r\n")},
		{name: "trusted source with a UNIX source address", remote: testProxy, data: unix},
		{name: "untrusted source with a forged header", remote: &net.TCPAddr{IP: net.IPv4(198, 51, 100, 9), Port: 40000}, data: proxyHeaderBytes(t, 2)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pipe, listener := pipeProxyListener(loopbackProxies, maxPendingProxyConns)
				accepted := acceptAsync(listener)
				client := dialProxy(t, pipe, test.remote, test.data)
				defer func() { _ = client.Close() }()

				requireClosedNow(t, client)
				requireNothingAccepted(t, accepted)
				require.NoError(t, listener.Close())
			})
		})
	}
}

// A trusted proxy that connects and sends nothing, such as a load balancer's health check, does not
// hold up the connections behind it, and is closed once the header timeout passes.
func TestProxyProtocolSilentConnectionDoesNotBlockAccept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pipe, listener := pipeProxyListener(loopbackProxies, maxPendingProxyConns)
		defer func() { _ = listener.Close() }()
		silent := dialProxy(t, pipe, testProxy, nil)
		defer func() { _ = silent.Close() }()
		client := dialProxy(t, pipe, testProxy, proxyHeaderBytes(t, 2))
		defer func() { _ = client.Close() }()

		start := time.Now()
		conn, err := listener.Accept()
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		assert.Zero(t, time.Since(start), "the silent connection held up the next one")
		assert.Equal(t, testClient, conn.RemoteAddr().String())

		_, err = silent.Read(make([]byte, 1))
		require.ErrorIs(t, err, io.EOF)
		assert.Equal(t, proxyHeaderTimeout, time.Since(start))
	})
}

func TestProxyProtocolClosesConnectionsPastThePendingLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pipe, listener := pipeProxyListener(loopbackProxies, 2)
		defer func() { _ = listener.Close() }()
		for range 2 {
			silent := dialProxy(t, pipe, testProxy, nil)
			defer func() { _ = silent.Close() }()
		}
		synctest.Wait()

		requireClosedNow(t, dialProxy(t, pipe, testProxy, nil))
	})
}

// Close closes the connections whose header is still being read and waits for their readers, but
// leaves the ones already handed out open.
func TestProxyProtocolCloseEndsPendingConnectionsOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pipe, listener := pipeProxyListener(loopbackProxies, maxPendingProxyConns)
		client := dialProxy(t, pipe, testProxy, proxyHeaderBytes(t, 1))
		defer func() { _ = client.Close() }()
		conn, err := listener.Accept()
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		silent := dialProxy(t, pipe, testProxy, nil)
		defer func() { _ = silent.Close() }()
		synctest.Wait()

		require.NoError(t, listener.Close())
		requireClosedNow(t, silent)
		go func() { _, _ = conn.Write([]byte("x")) }()
		_, err = client.Read(make([]byte, 1))
		require.NoError(t, err, "a connection already handed out stays open")
		_, err = listener.Accept()
		assert.ErrorIs(t, err, net.ErrClosed)
	})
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
