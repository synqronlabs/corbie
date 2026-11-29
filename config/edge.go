package config

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

// Edge configures an edge agent, `corbie edge`, which runs on a machine that holds sending IPs
// (core/docs/design/delivery.md, "Edge agents"). It depends on NATS alone and holds no platform
// credentials, so nothing here is resolved through OpenBao: its own credential is a seed file.
type Edge struct {
	AgentID string `koanf:"agent_id"`
	// DataDir holds the agent's counts of each IP's sends and the messages it is sending. It is on
	// an encrypted volume.
	DataDir string   `koanf:"data_dir"`
	NATS    EdgeNATS `koanf:"nats"`
	// Binds maps a public sending address to the local address that sends as it, where they differ.
	Binds []EdgeBind `koanf:"binds"`
	// MaxConcurrent bounds the deliveries in flight on the machine, and MaxInFlightPerIP those from
	// one IP.
	MaxConcurrent    int         `koanf:"max_concurrent"`
	MaxInFlightPerIP int         `koanf:"max_in_flight_per_ip"`
	Probes           ProbeServer `koanf:"probes"`
	Delivery         Delivery    `koanf:"delivery"`
}

// EdgeNATS is the agent's connection to the hub.
type EdgeNATS struct {
	URL           string `koanf:"url"`
	TLSCAFile     string `koanf:"tls_ca_file"`
	TLSServerName string `koanf:"tls_server_name"`
	// SeedFile is the agent's nkey seed, written by enrollment. The agent refuses to start when it
	// is readable by anyone but its owner.
	SeedFile string `koanf:"seed_file"`
}

// EdgeBind is one public address and the local address that sends as it.
type EdgeBind struct {
	Public string `koanf:"public"`
	Bind   string `koanf:"bind"`
}

// edgeDefaults are the defaults of the edge section.
func edgeDefaults() map[string]any {
	defaults := map[string]any{
		"edge.max_concurrent":       256,
		"edge.max_in_flight_per_ip": 16,
		"edge.probes.addr":          DefaultEdgeProbeAddr,
	}
	for key, value := range deliveryDefaults("edge.delivery") {
		defaults[key] = value
	}
	return defaults
}

// ResolveEdge validates the edge section.
func ResolveEdge(cfg Edge) (Edge, error) {
	cfg.AgentID = strings.TrimSpace(cfg.AgentID)
	if id, err := uuid.Parse(cfg.AgentID); err != nil || id == uuid.Nil {
		return cfg, fmt.Errorf("edge.agent_id must be the agent's UUID")
	}
	for name, path := range map[string]*string{"edge.data_dir": &cfg.DataDir, "edge.nats.seed_file": &cfg.NATS.SeedFile} {
		*path = strings.TrimSpace(*path)
		if *path == "" || !filepath.IsAbs(*path) {
			return cfg, fmt.Errorf("%s must be an absolute path", name)
		}
		*path = filepath.Clean(*path)
	}
	cfg.NATS.URL = strings.TrimSpace(cfg.NATS.URL)
	if cfg.NATS.URL == "" {
		return cfg, fmt.Errorf("edge.nats.url is required")
	}
	cfg.NATS.TLSCAFile = strings.TrimSpace(cfg.NATS.TLSCAFile)
	cfg.NATS.TLSServerName = strings.TrimSpace(cfg.NATS.TLSServerName)
	if _, err := cfg.BindMap(); err != nil {
		return cfg, err
	}
	if cfg.MaxConcurrent <= 0 || cfg.MaxInFlightPerIP <= 0 {
		return cfg, fmt.Errorf("edge.max_concurrent and edge.max_in_flight_per_ip must be positive")
	}
	cfg.Probes.Addr = strings.TrimSpace(cfg.Probes.Addr)
	if cfg.Probes.Addr == "" {
		cfg.Probes.Addr = DefaultEdgeProbeAddr
	}
	delivery, err := resolveDelivery("edge.delivery", cfg.Delivery)
	cfg.Delivery = delivery
	return cfg, err
}

// BindMap returns the binds by public address. A public address may be bound once.
func (cfg Edge) BindMap() (map[netip.Addr]netip.Addr, error) {
	binds := make(map[netip.Addr]netip.Addr, len(cfg.Binds))
	for i, bind := range cfg.Binds {
		public, err := netip.ParseAddr(strings.TrimSpace(bind.Public))
		if err != nil {
			return nil, fmt.Errorf("edge.binds[%d].public: %w", i, err)
		}
		local, err := netip.ParseAddr(strings.TrimSpace(bind.Bind))
		if err != nil {
			return nil, fmt.Errorf("edge.binds[%d].bind: %w", i, err)
		}
		if _, ok := binds[public]; ok {
			return nil, fmt.Errorf("edge.binds[%d].public %s is bound twice", i, public)
		}
		binds[public] = local
	}
	return binds, nil
}

// Outcomes configures `corbie outcomes`. It accepts DSNs through the accept path, configured by the
// accept section.
type Outcomes struct {
	Probes ProbeServer `koanf:"probes"`
}

// ResolveOutcomes fills the outcomes section's defaults.
func ResolveOutcomes(cfg Outcomes) Outcomes {
	cfg.Probes.Addr = strings.TrimSpace(cfg.Probes.Addr)
	if cfg.Probes.Addr == "" {
		cfg.Probes.Addr = DefaultOutcomesProbeAddr
	}
	return cfg
}

// Relay configures `corbie relay`, which delivers to workspace smarthosts with credentials it
// reads from OpenBao.
type Relay struct {
	Probes ProbeServer `koanf:"probes"`
	// ScratchDir holds the messages relay is sending.
	ScratchDir    string   `koanf:"scratch_dir"`
	MaxConcurrent int      `koanf:"max_concurrent"`
	Delivery      Delivery `koanf:"delivery"`
}

// relayDefaults are the defaults of the relay section. A smarthost listens on submission, so its
// direct MX port is unused.
func relayDefaults() map[string]any {
	defaults := map[string]any{
		"relay.max_concurrent": 64,
		"relay.probes.addr":    DefaultRelayProbeAddr,
	}
	for key, value := range deliveryDefaults("relay.delivery") {
		defaults[key] = value
	}
	return defaults
}

// ResolveRelay validates the relay section.
func ResolveRelay(cfg Relay) (Relay, error) {
	cfg.ScratchDir = strings.TrimSpace(cfg.ScratchDir)
	if cfg.ScratchDir == "" || !filepath.IsAbs(cfg.ScratchDir) {
		return cfg, fmt.Errorf("relay.scratch_dir must be an absolute path")
	}
	cfg.ScratchDir = filepath.Clean(cfg.ScratchDir)
	if cfg.MaxConcurrent <= 0 {
		return cfg, fmt.Errorf("relay.max_concurrent must be positive")
	}
	cfg.Probes.Addr = strings.TrimSpace(cfg.Probes.Addr)
	if cfg.Probes.Addr == "" {
		cfg.Probes.Addr = DefaultRelayProbeAddr
	}
	delivery, err := resolveDelivery("relay.delivery", cfg.Delivery)
	cfg.Delivery = delivery
	return cfg, err
}
