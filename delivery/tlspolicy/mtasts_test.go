// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package tlspolicy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stsServer answers the _mta-sts TXT query from a local DNS server and the policy fetch from an
// in-memory HTTP transport. Each field can change between lookups.
type stsServer struct {
	mu      sync.Mutex
	rcode   int
	txt     []string
	status  int
	policy  string
	fetches int
	onFetch func()
}

func (s *stsServer) set(update func(*stsServer)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	update(s)
}

func (s *stsServer) ServeDNS(w dns.ResponseWriter, request *dns.Msg) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reply := new(dns.Msg)
	reply.SetRcode(request, s.rcode)
	if s.rcode == dns.RcodeSuccess {
		for _, value := range s.txt {
			reply.Answer = append(reply.Answer, &dns.TXT{
				Hdr: dns.RR_Header{Name: request.Question[0].Name, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 60},
				Txt: []string{value},
			})
		}
	}
	_ = w.WriteMsg(reply)
}

func (s *stsServer) RoundTrip(request *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetches++
	if s.onFetch != nil {
		s.onFetch()
	}
	if s.status == 0 {
		return nil, errors.New("connection refused")
	}
	return &http.Response{
		StatusCode: s.status, Status: http.StatusText(s.status), Request: request,
		Body: io.NopCloser(strings.NewReader(s.policy)), Header: http.Header{},
	}, nil
}

type stsFixture struct {
	server *stsServer
	client *Client
	now    time.Time
	logs   *bytes.Buffer
}

func (f *stsFixture) advance(d time.Duration) { f.now = f.now.Add(d) }

func newSTSFixture(t *testing.T) *stsFixture {
	t.Helper()
	server := &stsServer{
		rcode: dns.RcodeSuccess, txt: []string{"v=STSv1; id=20260101T000000;"},
		status: http.StatusOK, policy: testPolicy,
	}
	conn, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	require.NoError(t, err)
	dnsServer := &dns.Server{PacketConn: conn, Handler: server}
	started := make(chan struct{})
	dnsServer.NotifyStartedFunc = func() { close(started) }
	go func() { _ = dnsServer.ActivateAndServe() }()
	<-started
	t.Cleanup(func() { _ = dnsServer.Shutdown() })

	logs := &bytes.Buffer{}
	fixture := &stsFixture{server: server, now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), logs: logs}
	fixture.client = NewWith(Options{
		Resolver: conn.LocalAddr().String(),
		HTTP:     &http.Client{Transport: server},
		Now:      func() time.Time { return fixture.now },
		Logger:   slog.New(slog.NewTextHandler(logs, nil)),
	})
	return fixture
}

func (f *stsFixture) lookup(t *testing.T) (Policy, bool, error) {
	t.Helper()
	return f.client.MTASTS(context.Background(), "Example.TEST.")
}

func TestMTASTSFetchesAndCachesAPublishedPolicy(t *testing.T) {
	f := newSTSFixture(t)
	policy, found, err := f.lookup(t)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, ModeEnforce, policy.Mode)

	f.advance(time.Hour)
	_, found, err = f.lookup(t)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, 1, f.server.fetches, "a policy within its refresh interval is not fetched again")
}

func TestMTASTSReportsNoPolicyWithoutAnError(t *testing.T) {
	cases := map[string]func(*stsServer){
		"nxdomain":           func(s *stsServer) { s.rcode = dns.RcodeNameError },
		"no record":          func(s *stsServer) { s.txt = nil },
		"other txt only":     func(s *stsServer) { s.txt = []string{"v=spf1 -all"} },
		"two sts records":    func(s *stsServer) { s.txt = []string{"v=STSv1; id=a1;", "v=STSv1; id=b2;"} },
		"invalid sts record": func(s *stsServer) { s.txt = []string{"v=STSv1; id=not-valid!;"} },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newSTSFixture(t)
			f.server.set(setup)
			_, found, err := f.lookup(t)
			require.NoError(t, err)
			assert.False(t, found)
			assert.Zero(t, f.server.fetches)
		})
	}
}

func TestMTASTSReturnsAnErrorWhenNothingIsCached(t *testing.T) {
	cases := map[string]func(*stsServer){
		"dns servfail":     func(s *stsServer) { s.rcode = dns.RcodeServerFailure },
		"fetch fails":      func(s *stsServer) { s.status = 0 },
		"fetch not found":  func(s *stsServer) { s.status = http.StatusNotFound },
		"malformed policy": func(s *stsServer) { s.policy = "version: STSv1\nmode: sometimes\n" },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newSTSFixture(t)
			f.server.set(setup)
			_, found, err := f.lookup(t)
			require.Error(t, err)
			assert.False(t, found)
		})
	}
}

func TestMTASTSKeepsApplyingACachedPolicyWhenARefreshFails(t *testing.T) {
	cases := map[string]func(*stsServer){
		"dns servfail":   func(s *stsServer) { s.rcode = dns.RcodeServerFailure },
		"fetch fails":    func(s *stsServer) { s.status = 0 },
		"fetch error":    func(s *stsServer) { s.status = http.StatusInternalServerError },
		"record removed": func(s *stsServer) { s.rcode = dns.RcodeNameError },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newSTSFixture(t)
			f.server.set(func(s *stsServer) { s.policy = strings.Replace(testPolicy, "86400", "604800", 1) })
			_, _, err := f.lookup(t)
			require.NoError(t, err)

			f.server.set(setup)
			f.advance(cacheTTL + time.Minute)
			policy, found, err := f.lookup(t)
			require.NoError(t, err)
			require.True(t, found, "a policy within its max_age is not dropped by a failed refresh")
			assert.Equal(t, ModeEnforce, policy.Mode)
			assert.True(t, policy.Allows("mx.example.test"))
		})
	}
}

func TestMTASTSLogsAFailedRefreshAndBacksOff(t *testing.T) {
	f := newSTSFixture(t)
	f.server.set(func(s *stsServer) { s.policy = strings.Replace(testPolicy, "86400", "604800", 1) })
	_, _, err := f.lookup(t)
	require.NoError(t, err)

	f.server.set(func(s *stsServer) { s.status = http.StatusServiceUnavailable })
	f.advance(cacheTTL + time.Minute)
	_, found, err := f.lookup(t)
	require.NoError(t, err)
	require.True(t, found)
	assert.Contains(t, f.logs.String(), "level=WARN")
	assert.Contains(t, f.logs.String(), "recipient_domain=example.test")
	assert.Equal(t, 2, f.server.fetches)

	f.advance(time.Minute)
	_, _, err = f.lookup(t)
	require.NoError(t, err)
	assert.Equal(t, 2, f.server.fetches, "a failed refresh is not retried on every delivery")

	f.server.set(func(s *stsServer) {
		s.status = http.StatusOK
		s.policy = strings.Replace(testPolicy, "enforce", "testing", 1)
	})
	f.advance(refreshRetry)
	policy, _, err := f.lookup(t)
	require.NoError(t, err)
	assert.Equal(t, ModeTesting, policy.Mode, "a successful refresh replaces the cached policy")
}

func TestMTASTSDropsACachedPolicyAfterItsMaxAge(t *testing.T) {
	f := newSTSFixture(t)
	f.server.set(func(s *stsServer) { s.policy = strings.Replace(testPolicy, "86400", "3600", 1) })
	_, _, err := f.lookup(t)
	require.NoError(t, err)

	f.server.set(func(s *stsServer) { s.status = 0 })
	f.advance(time.Hour)
	_, found, err := f.lookup(t)
	require.Error(t, err)
	assert.False(t, found)
}

func TestMTASTSLogsAMissingAnnouncementThatKeepsACachedPolicy(t *testing.T) {
	f := newSTSFixture(t)
	f.server.set(func(s *stsServer) { s.policy = strings.Replace(testPolicy, "86400", "604800", 1) })
	_, _, err := f.lookup(t)
	require.NoError(t, err)

	f.server.set(func(s *stsServer) { s.txt = nil })
	f.advance(cacheTTL + time.Minute)
	_, found, err := f.lookup(t)
	require.NoError(t, err)
	require.True(t, found)
	assert.Contains(t, f.logs.String(), "level=WARN")
	assert.Contains(t, f.logs.String(), "no longer published")
}

// A policy that reaches its max_age while a refresh is failing is not applied.
func TestMTASTSDoesNotApplyAPolicyThatExpiredDuringTheLookup(t *testing.T) {
	f := newSTSFixture(t)
	f.server.set(func(s *stsServer) { s.policy = strings.Replace(testPolicy, "86400", "604800", 1) })
	_, _, err := f.lookup(t)
	require.NoError(t, err)

	f.advance(7*24*time.Hour - time.Second)
	f.server.set(func(s *stsServer) {
		s.status = 0
		s.onFetch = func() { f.advance(2 * time.Second) }
	})
	_, found, err := f.lookup(t)
	require.Error(t, err)
	assert.False(t, found)
}

// A refresh that fails after another lookup stored a newer policy keeps the newer policy.
func TestMTASTSFailedRefreshKeepsANewerPolicy(t *testing.T) {
	client := NewWith(Options{})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	client.store("example.test", freshEntry(Policy{Mode: ModeEnforce, MaxAge: time.Hour}, now))
	stale, _ := client.cached("example.test")
	client.store("example.test", freshEntry(Policy{Mode: ModeTesting, MaxAge: time.Hour}, now))

	policy, found, err := client.fallBack(context.Background(), "example.test", stale, true, errors.New("fetch failed"))
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, ModeTesting, policy.Mode)
	current, _ := client.cached("example.test")
	assert.Equal(t, ModeTesting, current.policy.Mode)
}

func TestValidSTSRecord(t *testing.T) {
	cases := map[string]bool{
		"v=STSv1; id=20160831085700Z;":           true,
		"v=STSv1;id=abc":                         true,
		"v=STSv1 ; id=abc ; ext=x":               true,
		"v=STSv1;":                               false,
		"v=STSv1; id=;":                          false,
		"v=STSv1; id=abc; ext=":                  false,
		"v=STSv1; id=" + strings.Repeat("a", 33): false,
		"v=STSv1; junk":                          false,
	}
	for record, want := range cases {
		assert.Equal(t, want, isSTSv1(record) && validSTSRecord(record), record)
	}
}
