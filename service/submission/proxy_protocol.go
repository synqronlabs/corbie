// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/pires/go-proxyproto"
)

// proxyHeaderTimeout bounds how long a trusted proxy may take to send the PROXY header. A proxy
// sends it as soon as it connects, so this only ends a connection that will never carry one.
const proxyHeaderTimeout = 10 * time.Second

// withProxyProtocol makes listener speak the PROXY protocol (v1 and v2) when trusted names any
// proxies. A connection from a trusted proxy must open with a PROXY header, and its RemoteAddr is
// then the client address the header carries; a connection from anywhere else, or one without a
// valid header, is closed before it is served, so no one who can reach the port directly can choose
// the address they are limited by. With no trusted proxies the listener is returned as it is.
func withProxyProtocol(listener net.Listener, trusted []netip.Prefix) net.Listener {
	if len(trusted) == 0 {
		return listener
	}
	l := &proxyProtocolListener{
		Listener: &proxyproto.Listener{
			Listener:          listener,
			ConnPolicy:        trustedProxyPolicy(trusted),
			ReadHeaderTimeout: proxyHeaderTimeout,
		},
		ready:   make(chan net.Conn),
		errs:    make(chan error),
		closing: make(chan struct{}),
		closed:  make(chan struct{}),
	}
	go l.acceptLoop()
	return l
}

// proxyProtocolListener hands out only connections whose PROXY header has been read and is valid.
// Each header is read on its own goroutine, so a proxy that connects and sends nothing, such as a
// load balancer's TCP health check, holds only its own connection and never the accept loop.
type proxyProtocolListener struct {
	net.Listener
	ready chan net.Conn
	// errs carries accept errors to Accept, whose caller decides whether to go on.
	errs chan error
	// closing is closed by Close, and closed once accepting has stopped, with err the error that
	// stopped it.
	closing   chan struct{}
	closeOnce sync.Once
	closed    chan struct{}
	err       error
}

// Close stops accepting. Connections whose header is still being read are closed.
func (l *proxyProtocolListener) Close() error {
	l.closeOnce.Do(func() { close(l.closing) })
	return l.Listener.Close()
}

// Accept returns the next connection with a valid header, or an accept error.
func (l *proxyProtocolListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.ready:
		return conn, nil
	case err := <-l.errs:
		return nil, err
	case <-l.closed:
		return nil, l.err
	}
}

// acceptLoop accepts until the listener is closed. Any other error, such as running out of file
// descriptors, is passed to Accept and accepting goes on, as on a listener without the protocol.
func (l *proxyProtocolListener) acceptLoop() {
	for {
		conn, err := l.Listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			l.err = err
			close(l.closed)
			return
		}
		if err != nil {
			select {
			case l.errs <- err:
			case <-l.closing:
			}
			continue
		}
		go l.readHeader(conn)
	}
}

// readHeader passes conn on once its header is read, and closes it if the header is missing or
// invalid: its RemoteAddr would fall back to the proxy's own address, which is no client's.
func (l *proxyProtocolListener) readHeader(conn net.Conn) {
	if proxied, ok := conn.(*proxyproto.Conn); !ok || proxied.ProxyHeader() == nil {
		_ = conn.Close()
		return
	}
	select {
	case l.ready <- conn:
	case <-l.closed:
		_ = conn.Close()
	}
}

// trustedProxyPolicy requires a PROXY header from a trusted proxy and refuses every other source.
// The refusal wraps ErrInvalidUpstream, which closes only that connection and keeps the listener
// accepting.
func trustedProxyPolicy(trusted []netip.Prefix) proxyproto.ConnPolicyFunc {
	return func(opts proxyproto.ConnPolicyOptions) (proxyproto.Policy, error) {
		source, err := netip.ParseAddrPort(opts.Upstream.String())
		if err != nil {
			return proxyproto.REJECT, fmt.Errorf("%w: %w", proxyproto.ErrInvalidUpstream, err)
		}
		addr := source.Addr().Unmap()
		for _, prefix := range trusted {
			if prefix.Contains(addr) {
				return proxyproto.REQUIRE, nil
			}
		}
		return proxyproto.REJECT, fmt.Errorf("%w: %s is not a trusted proxy", proxyproto.ErrInvalidUpstream, addr)
	}
}
