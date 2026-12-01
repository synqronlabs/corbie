package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/delivery"
	"corbie.sh/delivery/smtp"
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
	return serveEdge(ctx, logger, cfg)
}

// checkSeedFile refuses a seed its owner alone cannot read: it is the agent's credential.
func checkSeedFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("edge.nats.seed_file: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("edge.nats.seed_file %s is readable by others than its owner (mode %v); make it 0600", path, info.Mode().Perm())
	}
	return nil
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
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: natsCfg.TLSServerName}
	if natsCfg.TLSCAFile != "" {
		pem, err := os.ReadFile(natsCfg.TLSCAFile)
		if err != nil {
			return nil, fmt.Errorf("edge.nats.tls_ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("edge.nats.tls_ca_file %s has no certificates", natsCfg.TLSCAFile)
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
	transport := smtp.NewRavenTransport(cfg.Delivery, edge.NewRelayCredentials(js.Conn(), agentID))
	defer func() { _ = transport.Close() }()
	holds := edge.NewHolds()
	sender, err := smtp.NewSender(smtp.SenderConfig{
		AgentID: cfg.AgentID, OutcomeSubject: bus.OutcomeSubject(agentID), ScratchDir: scratch, Logger: logger,
	}, smtp.SenderDeps{
		Transport: transport, Retrier: smtp.NewRetrier(delivery.NewRetryPolicy(cfg.Delivery.Retry)), Holds: holds,
		Suppression: edge.NewSuppression(suppression), Messages: store, Outcomes: client,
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
		CountersInterval: edgeCountersInterval, Version: Version(), Logger: logger,
	}, js, sender, client, holds, counters)
	if err != nil {
		return err
	}
	return agent.Run(ctx)
}
