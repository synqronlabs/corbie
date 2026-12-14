// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package characterize records what a mail-path service does with a message, so the
// characterization tests of mta, submission, and egress can pin it in golden files before the
// services are refactored (core/docs/style.md, "Limits enforced in CI").
//
// A test runs the service's real SMTP listener over an in-memory listener, so nothing touches the
// network. The services start cache goroutines that never stop, which a testing/synctest bubble
// does not allow, so the clock is real and the report normalizes the current time instead. A Recorder stands in for the bus and
// keeps every published message. A Report collects the SMTP replies, the published messages, and
// the spooled message bodies, normalizes the values that differ between runs (UUIDs, temporary
// paths, the current time), and compares the result with testdata/characterization/<name>.golden. Run the tests with
// -update to rewrite the golden files, and commit the change with the reason the behavior changed.
package characterize

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	messaging "corbie.sh/bus"
)

var update = flag.Bool("update", false, "rewrite the characterization golden files")

// Listener is an in-memory net.Listener. Dial returns the client end of a new pipe whose server
// end Accept returns. Both ends report TCP addresses, because the services read the client's IP.
type Listener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
	client net.Addr
	server net.Addr
}

// NewListener returns a listener whose connections come from client to server.
func NewListener(client, server *net.TCPAddr) *Listener {
	return &Listener{conns: make(chan net.Conn), closed: make(chan struct{}), client: client, server: server}
}

// Accept implements net.Listener.
func (l *Listener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

// Close implements net.Listener.
func (l *Listener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

// Addr implements net.Listener.
func (l *Listener) Addr() net.Addr { return l.server }

// Dial connects a new client.
func (l *Listener) Dial(ctx context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- addrConn{Conn: server, local: l.server, remote: l.client}:
		return addrConn{Conn: client, local: l.client, remote: l.server}, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type addrConn struct {
	net.Conn
	local, remote net.Addr
}

func (c addrConn) LocalAddr() net.Addr  { return c.local }
func (c addrConn) RemoteAddr() net.Addr { return c.remote }

// Published is one message a service published.
type Published struct {
	Subject string
	Message proto.Message
}

// Recorder is a messaging.Publisher that keeps what is published. Fail, when set, decides the
// error a publish to subject returns.
type Recorder struct {
	mu        sync.Mutex
	published []Published
	Fail      func(subject string) error
}

// Publish implements messaging.Publisher.
func (r *Recorder) Publish(_ context.Context, subject string, msg proto.Message, _ ...messaging.PublishOption) error {
	if r.Fail != nil {
		if err := r.Fail(subject); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.published = append(r.published, Published{Subject: subject, Message: proto.Clone(msg)})
	return nil
}

// Messages returns what has been published, in order.
func (r *Recorder) Messages() []Published {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.published)
}

// Report is the normalized record of one case.
type Report struct {
	start    time.Time
	buf      bytes.Buffer
	refs     []string
	replace  []string
	patterns []pattern
	ids      map[string]string
	spooled  map[string]string
	readFile func(ref string) ([]byte, error)
}

// NewReport returns an empty report. readSpool reads a message body by the reference a task
// carries; each service passes the reader for its spool, so the golden files do not depend on how
// the reference is spelled.
func NewReport(readSpool func(ref string) ([]byte, error)) *Report {
	return &Report{start: time.Now(), ids: map[string]string{}, spooled: map[string]string{}, readFile: readSpool}
}

// Redact replaces every occurrence of value with placeholder, applied before the UUID pass. Use it
// for temporary directories.
func (r *Report) Redact(value, placeholder string) {
	if value != "" {
		r.replace = append(r.replace, value, placeholder)
	}
}

type pattern struct {
	re          *regexp.Regexp
	placeholder string
}

// Normalize replaces every match of expr with placeholder, after the redactions. Use it for values a
// service generates at random (a Received header's ID) or derives from them (a digest over that
// header). A submatch, when expr has one, is replaced instead of the whole match.
func (r *Report) Normalize(expr, placeholder string) {
	r.patterns = append(r.patterns, pattern{re: regexp.MustCompile(expr), placeholder: placeholder})
}

// Section starts a titled section.
func (r *Report) Section(title string) {
	if r.buf.Len() > 0 {
		r.buf.WriteByte('\n')
	}
	fmt.Fprintf(&r.buf, "== %s\n", title)
}

// Linef adds one formatted line.
func (r *Report) Linef(format string, args ...any) {
	fmt.Fprintf(&r.buf, format, args...)
	r.buf.WriteByte('\n')
}

// Reply records an SMTP command and the reply it got.
func (r *Report) Reply(command string, code int, message string) {
	lines := strings.Split(message, "\n")
	for i, line := range lines {
		sep := " "
		if i < len(lines)-1 {
			sep = "-"
		}
		prefix := "S: "
		if i == 0 {
			prefix = "C: " + command + "\nS: "
		}
		fmt.Fprintf(&r.buf, "%s%d%s%s\n", prefix, code, sep, line)
	}
}

// Published records every published message, with its spooled body once per reference.
//
// A service publishes each recipient's task and its ledger events concurrently, so the order
// across recipients is not behavior. The report sorts them: first every message that carries a
// spool reference (the tasks), by content with UUIDs blanked; then the rest, by content with each
// UUID a task introduced written as that task's position, so an event follows the task it names.
func (r *Report) Published(tb testing.TB, messages []Published, spoolRef func(proto.Message) string) {
	tb.Helper()
	type rendered struct {
		m    Published
		text string
		ref  string
	}
	var tasks, rest []rendered
	for _, m := range messages {
		item := rendered{m: m, text: m.Subject + "\n" + renderMessage(tb, m.Message), ref: spoolRef(m.Message)}
		if item.ref != "" {
			tasks = append(tasks, item)
		} else {
			rest = append(rest, item)
		}
	}
	// Messages sort on their normalized text, so values that differ between runs, such as
	// signatures, do not decide the order.
	blank := func(text string) string {
		return uuidPattern.ReplaceAllString(r.applyPatterns(r.normalizeTimes(text)), "<uuid>")
	}
	slices.SortStableFunc(tasks, func(a, b rendered) int { return strings.Compare(blank(a.text), blank(b.text)) })
	known := map[string]string{}
	for i, task := range tasks {
		for _, id := range uuidPattern.FindAllString(task.text, -1) {
			if _, ok := known[id]; !ok {
				known[id] = fmt.Sprintf("<task-%03d>", i)
			}
		}
	}
	relative := func(text string) string {
		return uuidPattern.ReplaceAllStringFunc(text, func(id string) string {
			if name, ok := known[id]; ok {
				return name
			}
			return "<uuid>"
		})
	}
	slices.SortStableFunc(rest, func(a, b rendered) int { return strings.Compare(relative(a.text), relative(b.text)) })

	r.Section(fmt.Sprintf("published (%d)", len(messages)))
	for _, item := range slices.Concat(tasks, rest) {
		r.Linef("subject: %s", item.m.Subject)
		r.Linef("type: %s", proto.MessageName(item.m.Message))
		r.Linef("%s", strings.TrimPrefix(item.text, item.m.Subject+"\n"))
		if item.ref != "" {
			r.spool(tb, item.ref)
		}
	}
}

// renderMessage renders msg as indented JSON, followed by its header block as text.
func renderMessage(tb testing.TB, msg proto.Message) string {
	tb.Helper()
	message, headerBlock := splitHeaderBlock(msg)
	raw, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(message)
	if err != nil {
		tb.Fatalf("marshal %T: %v", msg, err)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, raw, "", "  "); err != nil {
		tb.Fatalf("indent %T: %v", msg, err)
	}
	text := indented.String()
	if headerBlock != "" {
		text += "\nheader_block:\n" + strings.TrimSuffix(strings.ReplaceAll(headerBlock, "\r\n", "\n"), "\n")
	}
	return text
}

// splitHeaderBlock returns msg without its header_block field, and the field as text, so a golden
// file shows a task's per-recipient headers as headers rather than as base64.
func splitHeaderBlock(msg proto.Message) (proto.Message, string) {
	field := msg.ProtoReflect().Descriptor().Fields().ByName("header_block")
	if field == nil || field.Kind() != protoreflect.BytesKind || !msg.ProtoReflect().Has(field) {
		return msg, ""
	}
	block := string(msg.ProtoReflect().Get(field).Bytes())
	clone := proto.Clone(msg)
	clone.ProtoReflect().Clear(field)
	return clone, block
}

func (r *Report) spool(tb testing.TB, ref string) {
	tb.Helper()
	if name, ok := r.spooled[ref]; ok {
		r.Linef("spooled: %s (above)", name)
		return
	}
	name := fmt.Sprintf("message-%d", len(r.spooled)+1)
	r.spooled[ref] = name
	// The reference's spelling is the spool's business (a path now, an object key after T11a), so
	// the report names the body instead.
	r.refs = append(r.refs, ref, "<spool:"+name+">")
	body, err := r.readFile(ref)
	if err != nil {
		r.Linef("spooled: %s unreadable: %v", name, err)
		return
	}
	r.Linef("spooled: %s", name)
	r.Linef("-----")
	r.buf.Write(bytes.ReplaceAll(body, []byte("\r\n"), []byte("\n")))
	if !bytes.HasSuffix(body, []byte("\n")) {
		r.buf.WriteByte('\n')
	}
	r.Linef("-----")
}

var (
	uuidPattern    = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	rfc3339Pattern = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
	rfc5322Pattern = regexp.MustCompile(`(Mon|Tue|Wed|Thu|Fri|Sat|Sun), \d{1,2} (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) \d{4} \d{2}:\d{2}:\d{2} [+-]\d{4}( \([A-Z]+\))?`)
	unixPattern    = regexp.MustCompile(`\b1[7-9]\d{8}(\d{3})?\b`)
)

// recent reports whether at lies within an hour of the run, which marks it as the current time
// rather than a value from a sample.
func (r *Report) recent(at time.Time) bool {
	return at.After(r.start.Add(-time.Hour)) && at.Before(time.Now().Add(time.Hour))
}

// normalizeTimes replaces timestamps of the current time with <now>, and today's date in paths
// with <today>. Timestamps from the samples are older and stay.
func (r *Report) normalizeTimes(text string) string {
	text = rfc3339Pattern.ReplaceAllStringFunc(text, func(v string) string {
		if at, err := time.Parse(time.RFC3339Nano, v); err == nil && r.recent(at) {
			return "<now>"
		}
		return v
	})
	text = rfc5322Pattern.ReplaceAllStringFunc(text, func(v string) string {
		at, err := time.Parse("Mon, 2 Jan 2006 15:04:05 -0700", strings.TrimSuffix(v, v[strings.LastIndex(v, " (")+1:]))
		if err != nil {
			at, err = time.Parse("Mon, 2 Jan 2006 15:04:05 -0700", v)
		}
		if err == nil && r.recent(at) {
			return "<now>"
		}
		return v
	})
	text = unixPattern.ReplaceAllStringFunc(text, func(v string) string {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return v
		}
		if len(v) == 13 && r.recent(time.UnixMilli(n)) {
			return "<now-unix-ms>"
		}
		if len(v) == 10 && r.recent(time.Unix(n, 0)) {
			return "<now-unix>"
		}
		return v
	})
	for _, layout := range []string{"2006/01/02", "2006-01-02", "20060102"} {
		text = strings.ReplaceAll(text, r.start.UTC().Format(layout), "<today>")
	}
	return text
}

// String returns the normalized report: redactions first, then each distinct UUID numbered in the
// order it first appears, so a report keeps which values are equal without their random values.
func (r *Report) String() string {
	text := strings.NewReplacer(r.refs...).Replace(r.buf.String())
	text = strings.NewReplacer(r.replace...).Replace(text)
	text = r.applyPatterns(r.normalizeTimes(text))
	return uuidPattern.ReplaceAllStringFunc(text, func(id string) string {
		id = strings.ToLower(id)
		if name, ok := r.ids[id]; ok {
			return name
		}
		name := fmt.Sprintf("<uuid-%d>", len(r.ids)+1)
		r.ids[id] = name
		return name
	})
}

// applyPatterns replaces what each Normalize pattern matches.
func (r *Report) applyPatterns(text string) string {
	for _, p := range r.patterns {
		text = p.re.ReplaceAllStringFunc(text, func(match string) string {
			sub := p.re.FindStringSubmatchIndex(match)
			if len(sub) < 4 || sub[2] < 0 {
				return p.placeholder
			}
			return match[:sub[2]] + p.placeholder + match[sub[3]:]
		})
	}
	return text
}

// Compare compares the report with testdata/characterization/<name>.golden, or rewrites the file
// under -update.
func Compare(tb testing.TB, name string, r *Report) {
	tb.Helper()
	path := filepath.Join("testdata", "characterization", name+".golden")
	got := r.String()
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			tb.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path) // #nosec G304 -- a fixed name under the package's testdata
	if errors.Is(err, os.ErrNotExist) {
		tb.Fatalf("%s is missing; run the test with -update to record it", path)
	}
	if err != nil {
		tb.Fatal(err)
	}
	if got != string(want) {
		tb.Errorf("%s does not match the recorded behavior.\n--- want\n%s\n--- got\n%s", path, want, got)
	}
}

//go:embed messages/*.eml
var samples embed.FS

// Sample returns the shared sample message name (messages/<name>.eml in this package) with CRLF
// line endings, as a client sends it.
func Sample(tb testing.TB, name string) []byte {
	tb.Helper()
	raw, err := samples.ReadFile("messages/" + name + ".eml")
	if err != nil {
		tb.Fatal(err)
	}
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(raw, []byte("\n"), []byte("\r\n"))
}
