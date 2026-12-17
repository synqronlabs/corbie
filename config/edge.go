// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"

	"uuid"
)

// Edge configures an edge agent, `corbie edge`, which runs on a machine that holds sending IPs
// (docs/design/delivery.md, "Edge agents"). It depends on NATS alone and holds no platform
// credentials, so nothing here is resolved through OpenBao: its own credential is a seed file.
type Edge struct {
	AgentID string `koanf:"agent_id"`
	// DataDir holds the agent's counts of each IP's sends and the messages it is sending. It is on
	// an encrypted volume.
	DataDir string   `koanf:"data_dir"`
	NATS    EdgeNATS `koanf:"nats"`
	// Binds declares the machine's sending addresses: each public address and the local address that
	// sends as it (the same address when there is no NAT). The agent reports every one.
	Binds []EdgeBind `koanf:"binds"`
	// MaxConcurrent bounds the deliveries in flight on the machine, and MaxInFlightPerIP those from
	// one IP.
	MaxConcurrent    int           `koanf:"max_concurrent"`
	MaxInFlightPerIP int           `koanf:"max_in_flight_per_ip"`
	Probes           ProbeServer   `koanf:"probes"`
	Delivery         Delivery      `koanf:"delivery"`
	Telemetry        EdgeTelemetry `koanf:"telemetry"`
}

// EdgeTelemetry configures the agent's OTLP export. An agent outside the cluster has no collector
// beside it, so export is off unless an operator names one it can reach.
type EdgeTelemetry struct {
	Enabled  bool   `koanf:"enabled"`
	Endpoint string `koanf:"endpoint"`
	// Insecure sends OTLP without TLS, for a collector on the agent's own host or network. Off,
	// the default, the agent verifies the collector's certificate against TLSCAFile, or the
	// system roots when it is empty.
	Insecure      bool   `koanf:"insecure"`
	TLSCAFile     string `koanf:"tls_ca_file"`
	TLSServerName string `koanf:"tls_server_name"`
	// HeadersFile holds headers sent with every export, one "Name: value" per line, such as the
	// collector's authorization. It holds a credential, so the agent refuses it when it is
	// readable by anyone but its owner.
	HeadersFile string `koanf:"headers_file"`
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

// resolveEdgeTelemetry validates the agent's OTLP export.
func resolveEdgeTelemetry(cfg EdgeTelemetry) (EdgeTelemetry, error) {
	cfg.Endpoint = strings.TrimSpace(cfg.Endpoint)
	cfg.TLSCAFile = strings.TrimSpace(cfg.TLSCAFile)
	cfg.TLSServerName = strings.TrimSpace(cfg.TLSServerName)
	cfg.HeadersFile = strings.TrimSpace(cfg.HeadersFile)
	if !cfg.Enabled {
		return cfg, nil
	}
	if cfg.Endpoint == "" {
		return cfg, fmt.Errorf("edge.telemetry.endpoint is required when edge.telemetry.enabled is true")
	}
	if cfg.Insecure && (cfg.TLSCAFile != "" || cfg.TLSServerName != "") {
		return cfg, fmt.Errorf("edge.telemetry.tls_ca_file and edge.telemetry.tls_server_name need TLS; unset edge.telemetry.insecure")
	}
	for name, path := range map[string]*string{"edge.telemetry.tls_ca_file": &cfg.TLSCAFile, "edge.telemetry.headers_file": &cfg.HeadersFile} {
		if *path == "" {
			continue
		}
		if !filepath.IsAbs(*path) {
			return cfg, fmt.Errorf("%s must be an absolute path", name)
		}
		*path = filepath.Clean(*path)
	}
	return cfg, nil
}

// edgeDefaults are the defaults of the edge section.
func edgeDefaults() map[string]any {
	defaults := map[string]any{
		"edge.max_concurrent":       256,
		"edge.max_in_flight_per_ip": 16,
		"edge.probes.addr":          DefaultEdgeProbeAddr,
		"edge.telemetry.enabled":    false,
		"edge.telemetry.insecure":   false,
	}
	for key, value := range deliveryDefaults("edge.delivery") {
		defaults[key] = value
	}
	return defaults
}

// ResolveEdge validates the edge section.
func ResolveEdge(cfg Edge) (Edge, error) {
	cfg.AgentID = strings.TrimSpace(cfg.AgentID)
	if id, err := uuid.Parse(cfg.AgentID); err != nil || id == uuid.Nil() {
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
	telemetry, err := resolveEdgeTelemetry(cfg.Telemetry)
	cfg.Telemetry = telemetry
	if err != nil {
		return cfg, err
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
