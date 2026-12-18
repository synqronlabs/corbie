// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"net/netip"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadedDefaults returns the edge section as its defaults set it.
func loadedDefaults(t *testing.T) Edge {
	t.Helper()
	k, _, err := loadLayers("", appDefaults)
	require.NoError(t, err)
	var edge Edge
	require.NoError(t, k.Unmarshal("edge", &edge))
	return edge
}

func validEdge(t *testing.T) Edge {
	t.Helper()
	edge := loadedDefaults(t)
	edge.AgentID = uuid.New().String()
	edge.DataDir = "/var/lib/corbie-edge/"
	edge.NATS = EdgeNATS{URL: "tls://bus.example:4222", SeedFile: "/var/lib/corbie-edge/agent.nk"}
	edge.Binds = []EdgeBind{{Public: "203.0.113.7", Bind: "10.0.0.7"}}
	return edge
}

func TestResolveEdge(t *testing.T) {
	resolved, err := ResolveEdge(validEdge(t))
	require.NoError(t, err)
	assert.Equal(t, "/var/lib/corbie-edge", resolved.DataDir)
	assert.Equal(t, DefaultEdgeProbeAddr, resolved.Probes.Addr)
	assert.Equal(t, 256, resolved.MaxConcurrent)
	assert.Equal(t, 16, resolved.MaxInFlightPerIP)
	assert.Equal(t, 25, resolved.Delivery.DirectMXPort)
	assert.True(t, resolved.Delivery.StartTLSOpportunistic)
	assert.Equal(t, 30, resolved.Delivery.Retry.Attempt1MinSeconds)
	assert.False(t, resolved.Telemetry.Enabled)
	assert.False(t, resolved.Telemetry.Insecure, "export is TLS unless declared otherwise")
	binds, err := resolved.BindMap()
	require.NoError(t, err)
	assert.Equal(t, map[netip.Addr]netip.Addr{netip.MustParseAddr("203.0.113.7"): netip.MustParseAddr("10.0.0.7")}, binds)
}

func TestResolveEdgeRefusesAnIncompleteSection(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*Edge)
		want   string
	}{
		{name: "agent id", change: func(e *Edge) { e.AgentID = "agent-1" }, want: "edge.agent_id"},
		{name: "data dir", change: func(e *Edge) { e.DataDir = "relative" }, want: "edge.data_dir"},
		{name: "seed file", change: func(e *Edge) { e.NATS.SeedFile = "" }, want: "edge.nats.seed_file"},
		{name: "url", change: func(e *Edge) { e.NATS.URL = " " }, want: "edge.nats.url"},
		{name: "bind", change: func(e *Edge) { e.Binds[0].Bind = "not-an-ip" }, want: "edge.binds[0].bind"},
		{name: "bound twice", change: func(e *Edge) { e.Binds = append(e.Binds, e.Binds[0]) }, want: "bound twice"},
		{name: "limits", change: func(e *Edge) { e.MaxInFlightPerIP = 0 }, want: "edge.max_in_flight_per_ip"},
		{name: "delivery", change: func(e *Edge) { e.Delivery.ConnectionPoolSize = 0 }, want: "edge.delivery.connection_pool_size"},
		{name: "retry", change: func(e *Edge) { e.Delivery.Retry.Attempt2MaxSeconds = 1 }, want: "edge.delivery.retry.attempt_2"},
		{name: "throttle", change: func(e *Edge) { e.Delivery.DestinationDefault.Burst = 0 }, want: "edge.delivery.destination_default.burst"},
		{name: "telemetry endpoint", change: func(e *Edge) { e.Telemetry.Enabled = true }, want: "edge.telemetry.endpoint"},
		{name: "telemetry insecure with a CA", change: func(e *Edge) {
			e.Telemetry = EdgeTelemetry{Enabled: true, Endpoint: "otel.example.test:4317", Insecure: true, TLSCAFile: "/etc/corbie/ca.pem"}
		}, want: "edge.telemetry.insecure"},
		{name: "telemetry relative headers file", change: func(e *Edge) {
			e.Telemetry = EdgeTelemetry{Enabled: true, Endpoint: "otel.example.test:4317", HeadersFile: "headers"}
		}, want: "edge.telemetry.headers_file"},
	} {
		t.Run(test.name, func(t *testing.T) {
			edge := validEdge(t)
			test.change(&edge)
			_, err := ResolveEdge(edge)
			require.ErrorContains(t, err, test.want)
		})
	}
}

func TestResolveOutcomes(t *testing.T) {
	assert.Equal(t, DefaultOutcomesProbeAddr, ResolveOutcomes(Outcomes{}).Probes.Addr)
	assert.Equal(t, ":9000", ResolveOutcomes(Outcomes{Probes: ProbeServer{Addr: " :9000 "}}).Probes.Addr)
}

func validDelivery() Delivery {
	return Delivery{
		EHLOHostname: "edge.example.test", DirectMXPort: 25,
		ConnectTimeoutSeconds: 30, ReadTimeoutSeconds: 300, WriteTimeoutSeconds: 300,
		ConnectionPoolSize: 5, MaxMessagesPerConnection: 100, MaxConnectionIdleSeconds: 300, BDATChunkBytes: 65536,
		Retry: SMTPEgressRetry{
			Attempt1MinSeconds: 1, Attempt1MaxSeconds: 2, Attempt2MinSeconds: 2, Attempt2MaxSeconds: 3,
			Attempt3MinSeconds: 3, Attempt3MaxSeconds: 4, Attempt4MinSeconds: 4, Attempt4MaxSeconds: 5,
			Attempt5MinSeconds: 5, Attempt5MaxSeconds: 6,
		},
		DestinationDefault: SMTPEgressThrottle{
			RatePerSecond: 1, Burst: 5, MaxConcurrency: 2,
			Adaptive: SMTPEgressAdaptiveThrottle{
				Enabled: true, WindowSeconds: DefaultSMTPEgressAdaptiveWindow, MinSamples: DefaultSMTPEgressAdaptiveMinSamples,
				MinRateMultiplier: DefaultSMTPEgressAdaptiveMinRate, RecoverySeconds: DefaultSMTPEgressAdaptiveRecovery,
			},
		},
	}
}

func TestResolveDeliveryAcceptsAdaptiveDestinationThrottle(t *testing.T) {
	resolved, err := resolveDelivery("edge.delivery", validDelivery())
	require.NoError(t, err)

	assert.True(t, resolved.DestinationDefault.Adaptive.Enabled)
	assert.Equal(t, DefaultSMTPEgressAdaptiveWindow, resolved.DestinationDefault.Adaptive.WindowSeconds)
	assert.Equal(t, DefaultSMTPEgressAdaptiveMinSamples, resolved.DestinationDefault.Adaptive.MinSamples)
	assert.Equal(t, DefaultSMTPEgressAdaptiveMinRate, resolved.DestinationDefault.Adaptive.MinRateMultiplier)
	assert.Equal(t, DefaultSMTPEgressAdaptiveRecovery, resolved.DestinationDefault.Adaptive.RecoverySeconds)
}

func TestResolveDeliveryRejectsInvalidAdaptiveDestinationThrottle(t *testing.T) {
	cfg := validDelivery()
	cfg.DestinationDefault.Adaptive.MinRateMultiplier = 1.1

	_, err := resolveDelivery("edge.delivery", cfg)

	require.ErrorContains(t, err, "edge.delivery.destination_default.adaptive.min_rate_multiplier")
}
