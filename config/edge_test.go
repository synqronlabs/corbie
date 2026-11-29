package config

import (
	"net/netip"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadedDefaults returns the edge and relay sections as their defaults set them.
func loadedDefaults(t *testing.T) (Edge, Relay) {
	t.Helper()
	k, _, err := loadLayers("", appDefaults)
	require.NoError(t, err)
	var edge Edge
	require.NoError(t, k.Unmarshal("edge", &edge))
	var relay Relay
	require.NoError(t, k.Unmarshal("relay", &relay))
	return edge, relay
}

func validEdge(t *testing.T) Edge {
	t.Helper()
	edge, _ := loadedDefaults(t)
	edge.AgentID = uuid.NewString()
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
	} {
		t.Run(test.name, func(t *testing.T) {
			edge := validEdge(t)
			test.change(&edge)
			_, err := ResolveEdge(edge)
			require.ErrorContains(t, err, test.want)
		})
	}
}

func TestResolveRelay(t *testing.T) {
	_, relay := loadedDefaults(t)
	_, err := ResolveRelay(relay)
	require.ErrorContains(t, err, "relay.scratch_dir")

	relay.ScratchDir = "/var/lib/corbie/relay"
	resolved, err := ResolveRelay(relay)
	require.NoError(t, err)
	assert.Equal(t, 64, resolved.MaxConcurrent)
	assert.Equal(t, DefaultRelayProbeAddr, resolved.Probes.Addr)
	assert.Equal(t, 300, resolved.Delivery.ReadTimeoutSeconds)
}

func TestResolveOutcomes(t *testing.T) {
	assert.Equal(t, DefaultOutcomesProbeAddr, ResolveOutcomes(Outcomes{}).Probes.Addr)
	assert.Equal(t, ":9000", ResolveOutcomes(Outcomes{Probes: ProbeServer{Addr: " :9000 "}}).Probes.Addr)
}

func TestEgressDeliverySettings(t *testing.T) {
	egress := SMTPEgress{EHLOHostname: "out.example", BDATChunkBytes: 4096, Retry: SMTPEgressRetry{JitterPercent: 5},
		DestinationDefault: SMTPEgressThrottle{Burst: 3}}
	delivery := egress.Delivery()
	assert.Equal(t, "out.example", delivery.EHLOHostname)
	assert.Equal(t, 4096, delivery.BDATChunkBytes)
	assert.Equal(t, egress.Retry, delivery.Retry)
	assert.Equal(t, egress.DestinationDefault, delivery.DestinationDefault)
}
