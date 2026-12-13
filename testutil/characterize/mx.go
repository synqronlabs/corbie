// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package characterize

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
)

// MX is a remote mail server that records what a delivering service sends it. It listens on
// loopback TCP, because the delivering services dial real addresses.
type MX struct {
	tb       testing.TB
	listener net.Listener
	opts     MXOptions
	wg       sync.WaitGroup
	mu       sync.Mutex
	sessions []*mxSession
}

// MXOptions sets what the server advertises and answers. A nil reply function answers 250.
type MXOptions struct {
	// Extensions are the EHLO keywords after the greeting line, such as "8BITMIME" or "DSN".
	Extensions []string
	// Mail answers MAIL FROM; it gets the command line.
	Mail func(line string) string
	// Rcpt answers RCPT TO; it gets the command line.
	Rcpt func(line string) string
	// Data answers the end of DATA.
	Data func() string
}

type mxSession struct {
	lines []string
}

// NewMX starts a server and stops it when the test ends.
func NewMX(tb testing.TB, opts MXOptions) *MX {
	tb.Helper()
	listener, err := (&net.ListenConfig{}).Listen(tb.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	mx := &MX{tb: tb, listener: listener, opts: opts}
	mx.wg.Go(mx.accept)
	tb.Cleanup(mx.Close)
	return mx
}

// Host returns the address the server listens on.
func (m *MX) Host() string {
	host, _, _ := net.SplitHostPort(m.listener.Addr().String())
	return host
}

// Port returns the port the server listens on.
func (m *MX) Port() int {
	addr, ok := m.listener.Addr().(*net.TCPAddr)
	if !ok {
		return 0
	}
	return addr.Port
}

// Close stops the server and waits for its sessions.
func (m *MX) Close() {
	_ = m.listener.Close()
	m.wg.Wait()
}

// Record adds what the server received, session by session, to the report. The client's EHLO
// name and the message lines are recorded exactly.
func (m *MX) Record(r *Report) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r.Section(fmt.Sprintf("remote mx received (%d sessions)", len(m.sessions)))
	for i, s := range m.sessions {
		r.Linef("-- session %d", i+1)
		for _, line := range s.lines {
			r.Linef("%s", line)
		}
	}
}

func (m *MX) accept() {
	for {
		conn, err := m.listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				m.tb.Logf("mx accept: %v", err)
			}
			return
		}
		session := &mxSession{}
		m.mu.Lock()
		m.sessions = append(m.sessions, session)
		m.mu.Unlock()
		m.wg.Go(func() { m.serve(conn, session) })
	}
}

func (m *MX) notef(s *mxSession, format string, args ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s.lines = append(s.lines, fmt.Sprintf(format, args...))
}

func (m *MX) serve(conn net.Conn, s *mxSession) {
	defer func() { _ = conn.Close() }()
	reader, writer := bufio.NewReader(conn), bufio.NewWriter(conn)
	reply := func(text string) bool {
		m.notef(s, "S: %s", text)
		_, err := writer.WriteString(text + "\r\n")
		return err == nil && writer.Flush() == nil
	}
	if !reply("220 mx.remote.example ESMTP") {
		return
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		m.notef(s, "C: %s", line)
		if !m.answer(reader, s, line, reply) {
			return
		}
	}
}

// answer replies to one command and reports whether the session goes on.
func (m *MX) answer(reader *bufio.Reader, s *mxSession, line string, reply func(string) bool) bool {
	upper := strings.ToUpper(line)
	switch {
	case strings.HasPrefix(upper, "EHLO"):
		return m.ehlo(reply)
	case strings.HasPrefix(upper, "MAIL FROM:"):
		return reply(answerOr(m.opts.Mail, line, "250 2.1.0 Ok"))
	case strings.HasPrefix(upper, "RCPT TO:"):
		return reply(answerOr(m.opts.Rcpt, line, "250 2.1.5 Ok"))
	case strings.HasPrefix(upper, "AUTH "):
		return reply("235 2.7.0 Authentication successful")
	case upper == "DATA":
		return m.data(reader, s, reply)
	case upper == "QUIT":
		reply("221 2.0.0 Bye")
		return false
	case upper == "RSET", upper == "NOOP":
		return reply("250 2.0.0 Ok")
	default:
		return reply("502 5.5.2 Command not recognized")
	}
}

func (m *MX) ehlo(reply func(string) bool) bool {
	lines := append([]string{"mx.remote.example"}, m.opts.Extensions...)
	for i, ext := range lines {
		sep := "-"
		if i == len(lines)-1 {
			sep = " "
		}
		if !reply("250" + sep + ext) {
			return false
		}
	}
	return true
}

// data reads a message up to its terminating dot, recording each line, and answers it.
func (m *MX) data(reader *bufio.Reader, s *mxSession, reply func(string) bool) bool {
	if !reply("354 End data with <CR><LF>.<CR><LF>") {
		return false
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return false
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "." {
			break
		}
		m.notef(s, "D: %s", line)
	}
	answer := "250 2.0.0 Ok: queued"
	if m.opts.Data != nil {
		answer = m.opts.Data()
	}
	return reply(answer)
}

func answerOr(fn func(string) string, line, fallback string) string {
	if fn == nil {
		return fallback
	}
	return fn(line)
}
