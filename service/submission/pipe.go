// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"net"
	"sync"
)

// pipeListener is an in-memory net.Listener. The HTTPS endpoint dials it to hand each request to
// the SMTP server as one connection, so an HTTP submission passes through the same session,
// source admission, and DATA handling as a client on port 587. No socket is opened.
type pipeListener struct {
	conns     chan net.Conn
	done      chan struct{}
	closeOnce sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

// Accept returns the next dialed connection, or net.ErrClosed once the listener is closed.
func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// Close stops Accept and every later dial. Connections already accepted stay open.
func (l *pipeListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return nil
}

// Addr names the listener for logs.
func (l *pipeListener) Addr() net.Addr {
	return pipeAddr{}
}

// dial returns the client end of a new connection whose server end reports remote as its peer,
// so source admission and the Received header see the HTTP client's address.
func (l *pipeListener) dial(ctx context.Context, remote net.Addr) (net.Conn, error) {
	server, client := net.Pipe()
	select {
	case l.conns <- &peerConn{Conn: server, remote: remote}:
		return client, nil
	case <-l.done:
	case <-ctx.Done():
	}
	_ = server.Close()
	_ = client.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, net.ErrClosed
}

// peerConn is a pipe end that reports the HTTP client as its remote address.
type peerConn struct {
	net.Conn
	remote net.Addr
}

func (c *peerConn) RemoteAddr() net.Addr { return c.remote }

func (c *peerConn) LocalAddr() net.Addr { return pipeAddr{} }

// pipeAddr is the address of the in-memory side of an HTTPS submission.
type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }

func (pipeAddr) String() string { return "https-submission" }
