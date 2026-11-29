package characterize

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/textproto"
	"testing"
)

// Client is an SMTP client that records every reply, including failures, in a Report.
type Client struct {
	tb     testing.TB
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
	c := &Client{tb: tb, conn: textproto.NewConn(conn), report: report}
	tb.Cleanup(func() { _ = c.conn.Close() })
	c.read("(connect)")
	return c
}

// Cmd sends one command line and returns the reply code.
func (c *Client) Cmd(line string) int {
	c.tb.Helper()
	if err := c.conn.PrintfLine("%s", line); err != nil {
		c.tb.Fatalf("send %q: %v", line, err)
	}
	return c.read(line)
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
