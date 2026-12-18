// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"uuid"

	"github.com/nats-io/nats.go"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/delivery"
	"corbie.sh/delivery/smtp"
	"corbie.sh/delivery/tlspolicy"
	"corbie.sh/service/edge"
	"corbie.sh/service/natscallout"
	"corbie.sh/store/spool"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

// edgeService names the command.
const edgeService = "edge"

// The agent's timings. A fetch waits briefly so that a stop is prompt; a delivery may take up to
// its timeout after the agent is told to stop, which bounds how long stopping drains.
const (
	edgeFetchWait        = 5 * time.Second
	edgeTaskTimeout      = 10 * time.Minute
	edgeReportInterval   = time.Minute
	edgeCountersInterval = 5 * time.Second
	edgeConnectTimeout   = 10 * time.Second
	edgeReconnectWait    = 5 * time.Second
)

func edgeCommand() Command {
	return Command{
		Name:    edgeService,
		Summary: "deliver the pools' tasks from this machine's sending IPs",
		Run:     runEdge,
	}
}

func runEdge(ctx context.Context, env Env, args []string) error {
	if len(args) > 0 && args[0] == "enroll" {
		return runEdgeEnroll(ctx, env, args[1:])
	}
	fs := flag.NewFlagSet(edgeService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, edgeService)
	}
	boot, err := config.LoadBootstrap()
	if err != nil {
		return fmt.Errorf("load bootstrap config: %w", err)
	}
	logger, err := telemetry.ConfigureDefaultLogger(env.Stdout, edgeService, boot.Env, boot.LogLevel)
	if err != nil {
		return fmt.Errorf("configure logger: %w", err)
	}
	app, err := config.Load(ctx, "")
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	cfg, err := config.ResolveEdge(app.Edge)
	if err != nil {
		return err
	}
	if err := checkSeedFile(cfg.NATS.SeedFile); err != nil {
		return err
	}
	if cfg.Telemetry.Enabled {
		exportOptions, err := edgeTelemetryOptions(cfg.Telemetry)
		if err != nil {
			return err
		}
		provider, err := telemetry.Init(ctx, edgeService, boot.Env, cfg.Telemetry.Endpoint, append(exportOptions, telemetry.WithServiceVersion(Version()))...)
		if err != nil {
			return fmt.Errorf("init telemetry: %w", err)
		}
		defer func() {
			shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serviceShutdownTimeout)
			defer cancel()
			if err := provider.Shutdown(shutCtx); err != nil {
				logger.Error("telemetry shutdown error", "err", err)
			}
		}()
	}
	return serveEdge(ctx, logger, cfg)
}

// runEdgeEnroll exchanges a single-use enrollment token for the agent's nkey seed and writes it
// where the agent expects it. It refuses to replace an existing seed: re-enrolling is a new
// credential, which an operator issues by rotating the agent instead.
func runEdgeEnroll(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(edgeService+" enroll", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	url := fs.String("url", "", "control-plane base URL, for example https://api.corbie.sh")
	seedFile := fs.String("seed-file", "", "seed file to write (default: edge.nats.seed_file)")
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("%w: %s enroll takes the enrollment token", ErrUsage, edgeService)
	}
	if strings.TrimSpace(*url) == "" {
		return fmt.Errorf("%w: %s enroll needs --url", ErrUsage, edgeService)
	}
	if strings.TrimSpace(*seedFile) == "" {
		cfg, err := config.Load(ctx, "")
		if err != nil {
			return fmt.Errorf("load config: %w", err)
		}
		*seedFile = cfg.Edge.NATS.SeedFile
	}
	if err := requireAbsent(*seedFile); err != nil {
		return err
	}
	credential, err := enrollEdgeAgent(ctx, *url, fs.Arg(0))
	if err != nil {
		return err
	}
	if err := writeEdgeSeed(*seedFile, credential.NKeySeed); err != nil {
		return err
	}
	env.printf("enrolled agent %s; seed written to %s\n", credential.AgentID, *seedFile)
	return nil
}

// edgeCredential is the control plane's answer to an enrollment exchange.
type edgeCredential struct {
	AgentID  string `json:"agent_id"`
	NKeySeed string `json:"nkey_seed"`
}

// enrollEdgeAgent exchanges a token for the agent's credential.
func enrollEdgeAgent(ctx context.Context, baseURL, token string) (edgeCredential, error) {
	payload, err := json.Marshal(struct {
		Token string `json:"token"`
	}{Token: token})
	if err != nil {
		return edgeCredential{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(baseURL, "/")+"/v1/edge-agents/enroll", bytes.NewReader(payload))
	if err != nil {
		return edgeCredential{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		return edgeCredential{}, fmt.Errorf("enroll: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4<<10))
		return edgeCredential{}, fmt.Errorf("enroll: control plane answered %s: %s", response.Status, strings.TrimSpace(string(body)))
	}
	var credential edgeCredential
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&credential); err != nil {
		return edgeCredential{}, fmt.Errorf("decode enrollment credential: %w", err)
	}
	if credential.AgentID == "" || credential.NKeySeed == "" {
		return edgeCredential{}, errors.New("enroll: the control plane returned no agent ID or seed")
	}
	return credential, nil
}

// requireAbsent refuses to replace an existing seed: re-enrolling is a rotation, not an exchange.
func requireAbsent(path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("seed file %s already exists; rotate the agent's credential instead", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check seed file: %w", err)
	}
	return nil
}

// writeEdgeSeed writes the agent's seed where only its owner can read it.
func writeEdgeSeed(path, seed string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create seed directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
		return fmt.Errorf("write seed file: %w", err)
	}
	return nil
}

// checkSeedFile refuses a seed its owner alone cannot read: it is the agent's credential.
func checkSeedFile(path string) error {
	return checkOwnerOnly("edge.nats.seed_file", path)
}

// checkOwnerOnly refuses a credential file that anyone but its owner can read.
func checkOwnerOnly(key, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s %s is readable by others than its owner (mode %v); make it 0600", key, path, info.Mode().Perm())
	}
	return nil
}

// readOwnerOnly reads the owner-only file at path. The mode is checked on the opened file, so a
// file swapped in after the check is never the one read.
func readOwnerOnly(key, path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- the operator configures this absolute path
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	defer f.Close() //nolint:errcheck
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s %s is readable by others than its owner (mode %v); make it 0600", key, path, info.Mode().Perm())
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return data, nil
}

// edgeTelemetryOptions builds the agent's OTLP transport: TLS unless the collector is declared
// insecure, and the headers file's headers.
func edgeTelemetryOptions(cfg config.EdgeTelemetry) ([]telemetry.Option, error) {
	var opts []telemetry.Option
	if !cfg.Insecure {
		tlsConfig, err := clientTLSConfig("edge.telemetry.tls_ca_file", cfg.TLSCAFile, cfg.TLSServerName)
		if err != nil {
			return nil, err
		}
		opts = append(opts, telemetry.WithExporterTLS(tlsConfig))
	}
	if cfg.HeadersFile != "" {
		headers, err := readHeadersFile(cfg.HeadersFile)
		if err != nil {
			return nil, err
		}
		opts = append(opts, telemetry.WithExporterHeaders(headers))
	}
	return opts, nil
}

// readHeadersFile reads "Name: value" lines; blank lines and lines starting with # are skipped.
// Errors name the line, never its value, which is usually a credential.
func readHeadersFile(path string) (map[string]string, error) {
	const key = "edge.telemetry.headers_file"
	data, err := readOwnerOnly(key, path)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{}
	for number, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		name, value = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value)
		if !ok || !validMetadataName(name) || !validMetadataValue(name, value) {
			return nil, fmt.Errorf("%s line %d is not a \"Name: value\" header", key, number+1)
		}
		headers[name] = value
	}
	return headers, nil
}

const metadataNameChars = "abcdefghijklmnopqrstuvwxyz0123456789-_."

// validMetadataName reports whether name is a gRPC metadata key: lowercase letters, digits, '-',
// '_', and '.'. The exporter silently drops any other key.
func validMetadataName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if !strings.ContainsRune(metadataNameChars, c) {
			return false
		}
	}
	return true
}

// validMetadataValue reports whether value can be sent under name. A "-bin" key carries any bytes;
// any other value must be printable ASCII, or gRPC refuses every export that carries it.
func validMetadataValue(name, value string) bool {
	if value == "" {
		return false
	}
	if strings.HasSuffix(name, "-bin") {
		return true
	}
	for i := range len(value) {
		if value[i] < 0x20 || value[i] > 0x7e {
			return false
		}
	}
	return true
}

// serveEdge runs the agent with the probe endpoints until ctx ends, connecting again whenever the
// agent's configuration generation changes, since its grant names its pools.
func serveEdge(ctx context.Context, logger *slog.Logger, cfg config.Edge) error {
	ready := &probes.ReadyFlag{}
	var connected atomic.Pointer[bus.Client]
	probeServer, err := probes.StartServer(cfg.Probes.Addr, probes.Options{Logger: logger, Ready: ready.IsReady,
		Checks: []probes.Check{probes.Named("nats", func(context.Context) error {
			if client := connected.Load(); client == nil || !client.IsConnected() {
				return errors.New("not connected")
			}
			return nil
		})}})
	if err != nil {
		return fmt.Errorf("start probe server: %w", err)
	}
	defer stopProbeServer(ctx, logger, ready, probeServer)
	logger.Info("starting", "service", edgeService, "agent_id", cfg.AgentID)
	for {
		client, err := connectEdge(cfg)
		if err != nil {
			return err
		}
		connected.Store(client)
		ready.SetReady(true)
		err = runEdgeAgent(ctx, logger, cfg, client)
		ready.SetReady(false)
		client.Close()
		switch {
		case errors.Is(err, edge.ErrReconfigured):
			logger.Info("edge configuration changed; connecting again")
		case ctx.Err() != nil:
			logger.Info("shutting down", "service", edgeService)
			return nil
		default:
			return err
		}
	}
}

// connectEdge connects to the hub as the agent: its nkey answers the server's nonce, and its
// replies arrive under its own inbox prefix, the only one its grant lets it subscribe to.
func connectEdge(cfg config.Edge) (*bus.Client, error) {
	nkey, err := nats.NkeyOptionFromSeed(cfg.NATS.SeedFile)
	if err != nil {
		return nil, fmt.Errorf("edge.nats.seed_file: %w", err)
	}
	options := []nats.Option{
		nkey,
		nats.Name("corbie-edge-" + cfg.AgentID),
		nats.CustomInboxPrefix(natscallout.AgentInboxPrefix(uuid.MustParse(cfg.AgentID))),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(edgeReconnectWait),
	}
	tlsConfig, err := edgeTLSConfig(cfg.NATS)
	if err != nil {
		return nil, err
	}
	if tlsConfig != nil {
		options = append(options, nats.Secure(tlsConfig))
	}
	client, err := bus.New(cfg.NATS.URL, edgeConnectTimeout, options...)
	if err != nil {
		return nil, fmt.Errorf("connect to nats: %w", err)
	}
	return client, nil
}

// edgeTLSConfig builds one TLS config with the CA and server name. Passing the CA separately
// from nats.Secure would discard it: Secure replaces the whole TLS config.
func edgeTLSConfig(natsCfg config.EdgeNATS) (*tls.Config, error) {
	if natsCfg.TLSCAFile == "" && natsCfg.TLSServerName == "" {
		return nil, nil
	}
	return clientTLSConfig("edge.nats.tls_ca_file", natsCfg.TLSCAFile, natsCfg.TLSServerName)
}

// clientTLSConfig verifies a server against the CA file at caFile (key names it in errors), or
// the system roots when caFile is empty, as serverName when that is set.
func clientTLSConfig(key, caFile, serverName string) (*tls.Config, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName}
	if caFile != "" {
		pem, err := os.ReadFile(caFile) // #nosec G304 -- the operator configures this absolute path
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s %s has no certificates", key, caFile)
		}
		tlsConfig.RootCAs = pool
	}
	return tlsConfig, nil
}

// runEdgeAgent builds the agent on client and runs it until ctx ends or it must reconnect.
func runEdgeAgent(ctx context.Context, logger *slog.Logger, cfg config.Edge, client *bus.Client) error {
	agentID := uuid.MustParse(cfg.AgentID)
	js := client.JetStream()
	store, err := spool.Open(ctx, js)
	if err != nil {
		return fmt.Errorf("open spool: %w", err)
	}
	suppression, err := js.KeyValue(ctx, bus.SuppressionBucket)
	if err != nil {
		return fmt.Errorf("open suppression: %w", err)
	}
	// A copy left by an agent that stopped mid-delivery belongs to a task that will be delivered
	// again, so the directory starts empty.
	scratch := filepath.Join(cfg.DataDir, "scratch")
	if err := os.RemoveAll(scratch); err != nil {
		return fmt.Errorf("clear scratch directory: %w", err)
	}
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return fmt.Errorf("create scratch directory: %w", err)
	}
	counters, err := edge.NewCounters(cfg.DataDir)
	if err != nil {
		return err
	}
	policy, err := tlspolicy.New(cfg.Delivery.AllowPrivateDestinations, logger)
	if err != nil {
		return fmt.Errorf("open TLS policy resolver: %w", err)
	}
	transport := smtp.NewRavenTransport(cfg.Delivery, edge.NewRelayCredentials(js.Conn(), agentID)).WithTLSPolicy(policy).WithLogger(logger)
	defer func() { _ = transport.Close() }()
	holds := edge.NewHolds()
	observer, err := edge.NewObserver()
	if err != nil {
		return fmt.Errorf("create edge telemetry instruments: %w", err)
	}
	sender, err := smtp.NewSender(smtp.SenderConfig{
		AgentID: cfg.AgentID, OutcomeSubject: bus.OutcomeSubject(agentID), ScratchDir: scratch, Logger: logger,
	}, smtp.SenderDeps{
		Transport: transport, Retrier: smtp.NewRetrier(delivery.NewRetryPolicy(cfg.Delivery.Retry)), Holds: holds,
		Suppression: edge.NewSuppression(suppression), Messages: store, Outcomes: client, Observer: observer,
	})
	if err != nil {
		return err
	}
	binds, err := cfg.BindMap()
	if err != nil {
		return err
	}
	agent, err := edge.NewAgent(edge.AgentConfig{
		AgentID: agentID, Binds: binds, MaxConcurrent: cfg.MaxConcurrent, MaxInFlightPerIP: cfg.MaxInFlightPerIP,
		FetchWait: edgeFetchWait, TaskTimeout: edgeTaskTimeout, ReportInterval: edgeReportInterval,
		CountersInterval: edgeCountersInterval, Version: Version(), Logger: logger, Observer: observer,
	}, js, sender, client, holds, counters)
	if err != nil {
		return err
	}
	return agent.Run(ctx)
}
