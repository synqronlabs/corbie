// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"context"
	"net/netip"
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
	agent, err := NewAgent(AgentConfig{
		AgentID: uuid.New(), Binds: binds, MaxConcurrent: 1, MaxInFlightPerIP: 1, FetchWait: time.Second,
		TaskTimeout: time.Second, ReportInterval: time.Minute, CountersInterval: time.Minute, Resolver: resolver,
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
