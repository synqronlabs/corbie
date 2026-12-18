// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	messaging "corbie.sh/bus"
	"corbie.sh/delivery/smtp"
)

// reportJS and reportPublisher stand in for the bus: a report reads neither.
type reportJS struct{ jetstream.JetStream }

type reportPublisher struct{}

func (reportPublisher) Publish(context.Context, string, proto.Message, ...messaging.PublishOption) error {
	return nil
}

// reportResolver answers PTR and forward lookups from fixed records.
type reportResolver struct {
	ptr     map[string]string
	forward map[string][]netip.Addr
}

func (r reportResolver) LookupAddr(_ context.Context, address string) ([]string, error) {
	if name, ok := r.ptr[address]; ok {
		return []string{name + "."}, nil
	}
	return nil, nil
}

func (r reportResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	return r.forward[host], nil
}

func newReportAgent(t *testing.T, binds map[netip.Addr]netip.Addr, resolver Resolver) *Agent {
	t.Helper()
	return newLoggingReportAgent(t, binds, resolver, nil)
}

func newLoggingReportAgent(t *testing.T, binds map[netip.Addr]netip.Addr, resolver Resolver, logger *slog.Logger) *Agent {
	t.Helper()
	agent, err := NewAgent(AgentConfig{
		AgentID: uuid.New(), Binds: binds, MaxConcurrent: 1, MaxInFlightPerIP: 1, FetchWait: time.Second,
		TaskTimeout: time.Second, ReportInterval: time.Minute, CountersInterval: time.Minute, Resolver: resolver,
		Logger: logger,
	}, reportJS{}, &smtp.Sender{}, reportPublisher{}, NewHolds(), nil)
	require.NoError(t, err)
	return agent
}

// A new agent holds no pools until the control plane assigns it addresses, and it is assigned an
// address only by reporting it, so it reports the sending addresses it declares from the start.
func TestReportIncludesDeclaredAddressesBeforeAnyPool(t *testing.T) {
	public, bind := netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("10.0.0.7")
	agent := newReportAgent(t, map[netip.Addr]netip.Addr{public: bind}, reportResolver{
		ptr:     map[string]string{"203.0.113.7": "egress.example.com"},
		forward: map[string][]netip.Addr{"egress.example.com": {public}},
	})

	report := agent.Report(context.Background(), time.Unix(1_800_000_000, 0))

	require.Len(t, report.GetIps(), 1)
	ip := report.GetIps()[0]
	assert.Equal(t, "203.0.113.7", ip.GetPublicIp())
	assert.Equal(t, "10.0.0.7", ip.GetBindIp())
	assert.Equal(t, "egress.example.com", ip.GetPtrHostname())
	assert.True(t, ip.GetFcrdnsOk())
}

// flakyResolver answers PTR lookups with err until it is cleared, then from fixed records.
type flakyResolver struct {
	reportResolver
	ptrErr, forwardErr error
}

func (r *flakyResolver) LookupAddr(ctx context.Context, address string) ([]string, error) {
	if r.ptrErr != nil {
		return nil, r.ptrErr
	}
	return r.reportResolver.LookupAddr(ctx, address)
}

func (r *flakyResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	if r.forwardErr != nil {
		return nil, r.forwardErr
	}
	return r.reportResolver.LookupNetIP(ctx, network, host)
}

func newFlakyReportAgent(t *testing.T, logs *bytes.Buffer) (*Agent, *flakyResolver) {
	t.Helper()
	public, bind := netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("10.0.0.7")
	resolver := &flakyResolver{reportResolver: reportResolver{
		ptr:     map[string]string{"203.0.113.7": "egress.example.com"},
		forward: map[string][]netip.Addr{"egress.example.com": {public}},
	}}
	agent := newLoggingReportAgent(t, map[netip.Addr]netip.Addr{public: bind}, resolver, slog.New(slog.NewTextHandler(logs, nil)))
	return agent, resolver
}

// A resolver that cannot answer says nothing about the IP's PTR, so the report must not read as a
// failed check, which would pause the IP.
func TestReportMarksAResolverFailureIndeterminate(t *testing.T) {
	timeout := &net.DNSError{Err: "i/o timeout", Name: "7.113.0.203.in-addr.arpa", IsTimeout: true}
	servfail := &net.DNSError{Err: "server misbehaving", Name: "egress.example.com", IsTemporary: true}
	for name, set := range map[string]func(*flakyResolver){
		"PTR timeout":      func(r *flakyResolver) { r.ptrErr = timeout },
		"forward SERVFAIL": func(r *flakyResolver) { r.forwardErr = servfail },
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			agent, resolver := newFlakyReportAgent(t, &logs)
			set(resolver)

			ip := agent.Report(context.Background(), time.Unix(1_800_000_000, 0)).GetIps()[0]

			assert.True(t, ip.GetFcrdnsIndeterminate())
			assert.False(t, ip.GetFcrdnsOk())
			assert.Zero(t, ip.GetFcrdnsCheckedAtUnixMs(), "no check has completed")
			assert.Contains(t, logs.String(), "edge FCrDNS lookup failed")
			assert.Contains(t, logs.String(), "ip=203.0.113.7")
			assert.Contains(t, logs.String(), "agent_id=")
		})
	}
}

// A lasting resolver failure keeps the last definitive result, is logged once rather than at every
// report, and is checked again at the next report rather than after fcrdnsInterval.
func TestReportKeepsTheLastResultThroughAResolverFailure(t *testing.T) {
	var logs bytes.Buffer
	agent, resolver := newFlakyReportAgent(t, &logs)
	checked := time.Unix(1_800_000_000, 0)
	require.True(t, agent.Report(context.Background(), checked).GetIps()[0].GetFcrdnsOk())

	resolver.ptrErr = &net.DNSError{Err: "server misbehaving", IsTemporary: true}
	later := checked.Add(fcrdnsInterval)
	for i := range 3 {
		ip := agent.Report(context.Background(), later.Add(time.Duration(i)*time.Minute)).GetIps()[0]
		assert.True(t, ip.GetFcrdnsIndeterminate())
		assert.True(t, ip.GetFcrdnsOk(), "the last definitive result")
		assert.Equal(t, "egress.example.com", ip.GetPtrHostname())
		assert.Equal(t, checked.UnixMilli(), ip.GetFcrdnsCheckedAtUnixMs())
	}
	assert.Equal(t, 1, strings.Count(logs.String(), "edge FCrDNS lookup failed"))

	resolver.ptrErr = nil
	recovered := later.Add(time.Hour / 2)
	ip := agent.Report(context.Background(), recovered).GetIps()[0]
	assert.False(t, ip.GetFcrdnsIndeterminate())
	assert.True(t, ip.GetFcrdnsOk())
	assert.Equal(t, recovered.UnixMilli(), ip.GetFcrdnsCheckedAtUnixMs())
	assert.Contains(t, logs.String(), "edge FCrDNS lookup recovered")
}

// A missing or mismatched record answers the check: it is a definitive failure, not a resolver
// failure.
func TestReportCountsAMissingRecordAsAFailedCheck(t *testing.T) {
	notFound := &net.DNSError{Err: "no such host", IsNotFound: true}
	for name, set := range map[string]func(*flakyResolver){
		"PTR NXDOMAIN":     func(r *flakyResolver) { r.ptrErr = notFound },
		"forward NXDOMAIN": func(r *flakyResolver) { r.forwardErr = notFound },
		"forward mismatch": func(r *flakyResolver) {
			r.forward = map[string][]netip.Addr{"egress.example.com": {netip.MustParseAddr("198.51.100.1")}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			agent, resolver := newFlakyReportAgent(t, &logs)
			set(resolver)
			now := time.Unix(1_800_000_000, 0)

			ip := agent.Report(context.Background(), now).GetIps()[0]

			assert.False(t, ip.GetFcrdnsIndeterminate())
			assert.False(t, ip.GetFcrdnsOk())
			assert.Equal(t, now.UnixMilli(), ip.GetFcrdnsCheckedAtUnixMs())
			assert.NotContains(t, logs.String(), "edge FCrDNS lookup failed")
		})
	}
}
