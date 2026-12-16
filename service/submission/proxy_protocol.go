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

// maxPendingProxyConns bounds the connections a listener holds between accepting them and handing
// them to source admission: those whose header is being read and those waiting to be admitted.
// Without the protocol the kernel's accept backlog sets that bound; past it a connection is closed.
const maxPendingProxyConns = 1024

// withProxyProtocol makes listener speak the PROXY protocol (v1 and v2) when trusted names any
// proxies. A connection from a trusted proxy must open with a PROXY header naming a TCP client,
// and its RemoteAddr is then that client's address; a connection from anywhere else, or one without
// such a header, is closed before it is served, so no one who can reach the port directly can
// choose the address they are limited by. With no trusted proxies the listener is returned as it
// is.
func withProxyProtocol(listener net.Listener, trusted []netip.Prefix) net.Listener {
	if len(trusted) == 0 {
		return listener
	}
	return newProxyProtocolListener(listener, trusted, maxPendingProxyConns)
}

// newProxyProtocolListener wraps listener, holding at most maxPending connections at once.
func newProxyProtocolListener(listener net.Listener, trusted []netip.Prefix, maxPending int) *proxyProtocolListener {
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
		slots:   make(chan struct{}, maxPending),
		reading: make(map[net.Conn]struct{}),
	}
	l.workers.Add(1)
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
	// slots holds one token for each pending connection.
	slots chan struct{}
	// reading holds the connections whose header is being read, which Close closes; nil once
	// closed. A connection leaves it before it is handed out, so Close never closes one that was.
	mu      sync.Mutex
	reading map[net.Conn]struct{}
	// workers are the accept loop and the header readers, which Close waits for.
	workers sync.WaitGroup
}

// Accept returns the next connection with a valid header, or an accept error.
func (l *proxyProtocolListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.ready:
		return conn, nil
	case err := <-l.errs:
		return nil, err
	case <-l.closing:
		return nil, net.ErrClosed
	case <-l.closed:
		return nil, l.err
	}
}

// Close stops accepting, closes the connections whose header is still being read, and returns once
// the accept loop and every header reader have. Connections already handed out stay open.
func (l *proxyProtocolListener) Close() error {
	l.closeOnce.Do(func() { close(l.closing) })
	err := l.Listener.Close()
	l.mu.Lock()
	for conn := range l.reading {
		_ = conn.Close()
	}
	l.reading = nil
	l.mu.Unlock()
	l.workers.Wait()
	return err
}

// acceptLoop accepts until the listener is closed. Any other error, such as running out of file
// descriptors, is passed to Accept and accepting goes on, as on a listener without the protocol.
func (l *proxyProtocolListener) acceptLoop() {
	defer l.workers.Done()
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
		if !l.startReading(conn) {
			_ = conn.Close()
			continue
		}
		l.workers.Add(1)
		go l.readHeader(conn)
	}
}

// startReading takes a pending slot for conn and records it as being read. It refuses when every
// slot is taken or the listener is closed.
func (l *proxyProtocolListener) startReading(conn net.Conn) bool {
	select {
	case l.slots <- struct{}{}:
	default:
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reading == nil {
		<-l.slots
		return false
	}
	l.reading[conn] = struct{}{}
	return true
}

// stopReading removes conn from the connections being read. It reports false when Close has
// already closed it.
func (l *proxyProtocolListener) stopReading(conn net.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.reading[conn]
	delete(l.reading, conn)
	return ok
}

// readHeader passes conn on once its header is read, and closes it if the header does not name a
// client: its RemoteAddr would fall back to the proxy's own address, or to one that is no TCP
// client's, and every such connection would share one identity in source admission.
func (l *proxyProtocolListener) readHeader(conn net.Conn) {
	defer l.workers.Done()
	defer func() { <-l.slots }()
	valid := proxiedClientValid(conn)
	if !l.stopReading(conn) {
		return
	}
	if !valid {
		_ = conn.Close()
		return
	}
	select {
	case l.ready <- conn:
	case <-l.closing:
		_ = conn.Close()
	}
}

// proxiedClientValid reads conn's PROXY header and reports whether it names the client: a PROXY
// command whose source is a TCP address, or a LOCAL command, which the proxy sends for its own
// health checks and which keeps the proxy's address.
func proxiedClientValid(conn net.Conn) bool {
	proxied, ok := conn.(*proxyproto.Conn)
	if !ok {
		return false
	}
	header := proxied.ProxyHeader()
	if header == nil {
		return false
	}
	if header.Command.IsLocal() {
		return true
	}
	source, ok := header.SourceAddr.(*net.TCPAddr)
	return ok && source.IP != nil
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
