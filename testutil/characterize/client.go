// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package characterize

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/textproto"
	"testing"
)

// Client is an SMTP client that records every reply, including failures, in a Report.
type Client struct {
	tb     testing.TB
	pipe   net.Conn // the connection as dialed, under any TLS
	raw    net.Conn
	conn   *textproto.Conn
	report *Report
}

// Connect dials l, records the greeting, and returns the client.
func Connect(ctx context.Context, tb testing.TB, l *Listener, report *Report) *Client {
	tb.Helper()
	conn, err := l.Dial(ctx)
	if err != nil {
		tb.Fatalf("dial: %v", err)
	}
	c := &Client{tb: tb, pipe: conn, raw: conn, conn: textproto.NewConn(conn), report: report}
	tb.Cleanup(c.Close)
	c.read("(connect)")
	return c
}

// Cmd sends one command line and returns the reply code.
func (c *Client) Cmd(line string) int {
	c.tb.Helper()
	return c.CmdAs(line, line)
}

// CmdAs sends line but records it as shown, for a command that carries credentials.
func (c *Client) CmdAs(line, shown string) int {
	c.tb.Helper()
	if err := c.conn.PrintfLine("%s", line); err != nil {
		c.tb.Fatalf("send %q: %v", shown, err)
	}
	return c.read(shown)
}

// Close closes the connection, so the server's shutdown does not wait for it. It closes the pipe
// under any TLS: a TLS close writes an alert, which a pipe holds until the server reads it.
func (c *Client) Close() {
	_ = c.pipe.Close()
}

// StartTLS sends STARTTLS and, when the server agrees, continues over TLS. The certificate is not
// verified: the servers under test use throwaway certificates.
func (c *Client) StartTLS(serverName string) int {
	c.tb.Helper()
	code := c.Cmd("STARTTLS")
	if code != 220 {
		return code
	}
	tlsConn := tls.Client(c.raw, &tls.Config{ServerName: serverName, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) // #nosec G402 -- a test client talking to a throwaway certificate
	if err := tlsConn.HandshakeContext(c.tb.Context()); err != nil {
		c.tb.Fatalf("tls handshake: %v", err)
	}
	c.raw = tlsConn
	c.conn = textproto.NewConn(tlsConn)
	return code
}

// Data sends DATA and, when the server is ready, the message, dot-stuffed and terminated. It
// returns the final reply code, or the DATA reply code when the server refused DATA.
func (c *Client) Data(message []byte) int {
	c.tb.Helper()
	if code := c.Cmd("DATA"); code != 354 {
		return code
	}
	w := c.conn.DotWriter()
	if _, err := w.Write(bytes.ReplaceAll(message, []byte("\r\n"), []byte("\n"))); err != nil {
		c.tb.Fatalf("write message: %v", err)
	}
	if err := w.Close(); err != nil {
		c.tb.Fatalf("end message: %v", err)
	}
	return c.read("(message)")
}

func (c *Client) read(command string) int {
	c.tb.Helper()
	// With expectCode 0, ReadResponse checks no code: an error is the connection's.
	code, message, err := c.conn.ReadResponse(0)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) {
		c.report.Linef("C: %s", command)
		c.report.Linef("S: (connection closed)")
		return 0
	}
	if err != nil {
		c.tb.Fatalf("read reply to %q: %v", command, err)
	}
	c.report.Reply(command, code, message)
	return code
}
