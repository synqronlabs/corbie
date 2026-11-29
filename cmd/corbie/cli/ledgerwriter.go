package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"time"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/service/ledgerwriter"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

// ledgerWriterService names the command when it reads its secrets.
const ledgerWriterService = "ledgerwriter"

// ledgerWriterOTLPEndpoint receives the command's telemetry when no OTEL_EXPORTER_OTLP_ENDPOINT
// or signal-specific endpoint is set: the address cmd/ledger-writer exported to.
const ledgerWriterOTLPEndpoint = "localhost:4317"

// ledgerWriterShutdownTimeout bounds the waits that follow cancellation: flushing telemetry and
// stopping the probe server.
const ledgerWriterShutdownTimeout = 5 * time.Second

func ledgerWriterCommand() Command {
	return Command{
		Name:    ledgerWriterService,
		Summary: "persist mail ledger events into ClickHouse",
		Run:     runLedgerWriter,
	}
}

// ledgerWriterApp is everything the command opens before it serves. close releases it in the
// reverse order of opening; each failure is logged, because the command is stopping either way.
type ledgerWriterApp struct {
	logger    *slog.Logger
	provider  config.SecretProvider
	telemetry *telemetry.Provider
	bus       *bus.Client
	writer    *ledgerwriter.ClickHouseWriter
	service   *ledgerwriter.Service
	cfg       config.LedgerWriter
}

func runLedgerWriter(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(ledgerWriterService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, ledgerWriterService)
	}

	app, err := openLedgerWriter(ctx, env)
	if err != nil {
		return err
	}
	defer app.close(ctx)
	return app.serve(ctx)
}

// openLedgerWriter resolves configuration and connects each dependency, in the order mxRaven's
// cmd/ledger-writer opened them. A failure closes what was already opened.
func openLedgerWriter(ctx context.Context, env Env) (*ledgerWriterApp, error) {
	boot, err := config.LoadBootstrap()
	if err != nil {
		return nil, fmt.Errorf("load bootstrap config: %w", err)
	}
	logger, err := telemetry.ConfigureDefaultLogger(env.Stdout, ledgerWriterService, boot.Env, boot.LogLevel)
	if err != nil {
		return nil, fmt.Errorf("configure logger: %w", err)
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	provider, err := config.NewRuntimeSecretProvider(ctx, boot)
	if err != nil {
		return nil, fmt.Errorf("open secret provider: %w", err)
	}
	app := &ledgerWriterApp{logger: logger, provider: provider}
	if err := app.connect(ctx, cfg, boot); err != nil {
		app.close(ctx)
		return nil, err
	}
	return app, nil
}

// connect resolves the secrets, starts telemetry, and opens the bus, the ClickHouse writer, and
// the service. It checks the ledger schema instead of migrating it: only corbie migrate writes it.
func (a *ledgerWriterApp) connect(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	var err error
	cfg.NATS, err = config.ResolveNATSSecrets(ctx, a.provider, ledgerWriterService, cfg.NATS)
	if err != nil {
		return fmt.Errorf("resolve nats secrets: %w", err)
	}
	cfg.ClickHouse, err = config.ResolveClickHouseSecrets(ctx, a.provider, ledgerWriterService, cfg.ClickHouse)
	if err != nil {
		return fmt.Errorf("resolve clickhouse secrets: %w", err)
	}
	cfg.ClickHouse, err = config.ResolveClickHouse(cfg.ClickHouse)
	if err != nil {
		return fmt.Errorf("resolve clickhouse: %w", err)
	}
	a.cfg, err = config.ResolveLedgerWriter(cfg.LedgerWriter)
	if err != nil {
		return fmt.Errorf("resolve ledger writer: %w", err)
	}
	a.telemetry, err = telemetry.Init(ctx, ledgerWriterService, boot.Env, ledgerWriterOTLPEndpoint)
	if err != nil {
		return fmt.Errorf("init telemetry: %w", err)
	}
	a.bus, err = bus.Connect(cfg.NATS.ConnectionConfig(cfg.Env))
	if err != nil {
		return fmt.Errorf("connect to nats: %w", err)
	}
	a.writer, err = ledgerwriter.NewClickHouseWriter(cfg.ClickHouse.DSN, cfg.ClickHouse)
	if err != nil {
		return fmt.Errorf("create clickhouse writer: %w", err)
	}
	if err := a.writer.VerifySchema(ctx); err != nil {
		return fmt.Errorf("clickhouse schema is not ready: %w", err)
	}
	a.service, err = ledgerwriter.New(ledgerwriter.Options{
		Config:    a.cfg,
		Logger:    a.logger,
		Messaging: a.bus,
		Writer:    a.writer,
	})
	if err != nil {
		return fmt.Errorf("create ledger writer service: %w", err)
	}
	return nil
}

// serve runs the consumer and the probe server until the context ends or either of them fails.
func (a *ledgerWriterApp) serve(ctx context.Context) error {
	a.logger.Info("starting", "service", ledgerWriterService)
	ready := &probes.ReadyFlag{}
	probeServer, err := probes.StartServer(a.cfg.Probes.Addr, probes.Options{
		Logger: a.logger,
		Ready:  ready.IsReady,
		Checks: []probes.Check{
			probes.NATS(a.bus),
			probes.Named("consumer", a.service.ConsumerHealth),
			probes.Named("clickhouse", a.writer.Ping),
		},
	})
	if err != nil {
		return fmt.Errorf("start probe server: %w", err)
	}
	defer a.stopProbes(ctx, ready, probeServer)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 1)
	ready.SetReady(true)
	go func() { errCh <- a.service.Run(runCtx) }()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("ledger writer stopped: %w", err)
		}
	case err := <-probeServer.Errors():
		// The probe listener is how the deployment sees this process, so losing it stops the
		// consumer with it rather than leaving a process nothing can observe.
		cancel()
		if runErr := <-errCh; runErr != nil && !errors.Is(runErr, context.Canceled) {
			return fmt.Errorf("ledger writer stopped: %w", runErr)
		}
		if err != nil {
			return fmt.Errorf("probe server stopped: %w", err)
		}
	}
	a.logger.Info("shutting down", "service", ledgerWriterService)
	return nil
}

// stopProbes closes the readiness gate and shuts the probe server down.
func (a *ledgerWriterApp) stopProbes(ctx context.Context, ready *probes.ReadyFlag, server *probes.Server) {
	ready.SetReady(false)
	shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ledgerWriterShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutCtx); err != nil {
		a.logger.Error("failed to stop probe server", "err", err)
	}
}

// close releases what connect opened, newest first.
func (a *ledgerWriterApp) close(ctx context.Context) {
	if a == nil {
		return
	}
	if a.writer != nil {
		if err := a.writer.Close(); err != nil {
			a.logger.Error("failed to close clickhouse writer", "err", err)
		}
	}
	if a.bus != nil {
		a.bus.Close()
	}
	if a.telemetry != nil {
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ledgerWriterShutdownTimeout)
		defer cancel()
		if err := a.telemetry.Shutdown(shutCtx); err != nil {
			a.logger.Error("telemetry shutdown error", "err", err)
		}
	}
	if a.provider != nil {
		if err := config.CloseSecretProvider(a.provider); err != nil {
			a.logger.Error("failed to close runtime secret provider", "err", err)
		}
	}
}
