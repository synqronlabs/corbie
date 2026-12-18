// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"flag"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/ledger"
	"corbie.sh/service/outcomes"
	"corbie.sh/store/postgres"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/spool"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

// outcomesService names the command when it reads its secrets.
const outcomesService = "outcomes"

func outcomesCommand() Command {
	return Command{
		Name:    outcomesService,
		Summary: "turn delivery outcomes into ledger events, client status, and DSNs",
		Run:     runOutcomes,
	}
}

// outcomesApp is everything the command opens before it consumes. close releases it newest first.
type outcomesApp struct {
	logger      *slog.Logger
	vault       *config.ManagedVaultClient
	provider    config.SecretProvider
	telemetry   *telemetry.Provider
	pool        *pgxpool.Pool
	bus         *bus.Client
	service     *outcomes.Service
	consumer    jetstream.ConsumeContext
	probeAddr   string
	probeChecks []probes.Check
}

func runOutcomes(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(outcomesService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, outcomesService)
	}
	boot, err := config.LoadBootstrap()
	if err != nil {
		return fmt.Errorf("load bootstrap config: %w", err)
	}
	logger, err := telemetry.ConfigureDefaultLogger(env.Stdout, outcomesService, boot.Env, boot.LogLevel)
	if err != nil {
		return fmt.Errorf("configure logger: %w", err)
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	app := &outcomesApp{logger: logger}
	defer app.close(ctx)
	if err := app.connect(ctx, cfg, boot); err != nil {
		return err
	}
	return app.serve(ctx)
}

// connect opens Vault and the secret provider, resolves the secrets, then opens telemetry,
// Postgres, the bus, and the service.
func (a *outcomesApp) connect(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	var err error
	if a.vault, err = config.NewManagedVaultClient(ctx, boot); err != nil {
		return fmt.Errorf("open vault client: %w", err)
	}
	if a.provider, err = config.NewRuntimeSecretProviderWithVaultClient(ctx, boot, a.vault.Client()); err != nil {
		return fmt.Errorf("open secret provider: %w", err)
	}
	if err := resolveOutcomesSecrets(ctx, a.provider, cfg); err != nil {
		return err
	}
	if a.telemetry, err = telemetry.Init(ctx, outcomesService, boot.Env, serviceOTLPEndpoint, telemetry.WithServiceVersion(Version())); err != nil {
		return fmt.Errorf("init telemetry: %w", err)
	}
	if a.pool, err = postgres.New(ctx, cfg.DB); err != nil {
		return fmt.Errorf("open postgres pool: %w", err)
	}
	if err := verifyPostgresSchema(ctx, a.pool); err != nil {
		return err
	}
	if a.bus, err = bus.Connect(cfg.NATS.ConnectionConfig(cfg.Env)); err != nil {
		return fmt.Errorf("connect to nats: %w", err)
	}
	if err := a.bus.VerifyStream(ctx, bus.OutcomesStreamName, bus.OutcomesSubjectWildcard); err != nil {
		return fmt.Errorf("verify outcomes stream: %w", err)
	}
	if err := ledger.VerifyStream(ctx, a.bus); err != nil {
		return fmt.Errorf("verify mail ledger stream: %w", err)
	}
	return a.openService(ctx, cfg, boot)
}

// resolveOutcomesSecrets fills in the credentials every dependency authenticates with, the
// platform signing keys, and the notification and one-click signing keys.
func resolveOutcomesSecrets(ctx context.Context, provider config.SecretProvider, cfg *config.App) error {
	var err error
	if cfg.DB, err = config.ResolveDatabaseSecrets(ctx, provider, outcomesService, cfg.DB); err != nil {
		return fmt.Errorf("resolve database secrets: %w", err)
	}
	if cfg.NATS, err = config.ResolveNATSSecrets(ctx, provider, outcomesService, cfg.NATS); err != nil {
		return fmt.Errorf("resolve nats secrets: %w", err)
	}
	if cfg.MailNotify, err = config.ResolveMailNotifySecrets(ctx, provider, outcomesService, cfg.MailNotify); err != nil {
		return fmt.Errorf("resolve mail notification secrets: %w", err)
	}
	if cfg.Accept, err = config.ResolveAcceptSecrets(ctx, provider, outcomesService, cfg.Accept); err != nil {
		return fmt.Errorf("resolve accept secrets: %w", err)
	}
	if cfg.SMTPFeedback.OneClick.BaseURL != "" || len(cfg.SMTPFeedback.OneClick.Signing.Keys) > 0 {
		cfg.SMTPFeedback.OneClick.Signing, err = config.ResolveHMACKeyRingSecrets(ctx, provider, outcomesService, feedbackOneClickSigningLabel, cfg.SMTPFeedback.OneClick.Signing)
		if err != nil {
			return fmt.Errorf("resolve one-click signing secrets: %w", err)
		}
	}
	return nil
}

// openService builds the accept path that DSNs go through and the client notifications, then
// the service. DSNs are recorded as the delivery stage's, as the egress copy recorded them.
func (a *outcomesApp) openService(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	queries := db.New(a.pool)
	acceptCfg, err := config.ResolveAccept(cfg.Accept)
	if err != nil {
		return fmt.Errorf("resolve accept config: %w", err)
	}
	deps := acceptorDeps{bus: a.bus, vault: a.vault, mountPath: boot.Vault.MountPath, queries: queries}
	acceptor, err := deps.newAcceptor(ctx, ledger.SourceSMTPEgress, cfg, acceptCfg)
	if err != nil {
		return err
	}
	store, err := spool.Open(ctx, a.bus.JetStream())
	if err != nil {
		return fmt.Errorf("open spool: %w", err)
	}
	returner, err := outcomes.NewDSNReturner(acceptor, store, acceptCfg.PlatformSigning.Domain, acceptCfg.Scratch.Dir)
	if err != nil {
		return err
	}
	notifications, err := newAcceptedNotifications(a.bus, queries, cfg.MailNotify)
	if err != nil {
		return err
	}
	if a.service, err = outcomes.New(outcomes.Options{
		Logger: a.logger, Ledger: a.bus, Notifications: notifications.Publisher, DSN: returner,
	}); err != nil {
		return err
	}
	a.probeAddr = config.ResolveOutcomes(cfg.Outcomes).Probes.Addr
	a.probeChecks = []probes.Check{
		probes.Database(a.pool.Ping),
		probes.NATS(a.bus),
		probes.Directory("scratch", acceptCfg.Scratch.Dir),
		probes.Named("consumer", func(context.Context) error { return a.bus.ConsumerHealth() }),
	}
	return nil
}

// serve consumes outcomes and runs the probe endpoints until the context ends or the probe server
// fails.
func (a *outcomesApp) serve(ctx context.Context) error {
	ready := &probes.ReadyFlag{}
	probeServer, err := probes.StartServer(a.probeAddr, probes.Options{Logger: a.logger, Ready: ready.IsReady, Checks: a.probeChecks})
	if err != nil {
		return fmt.Errorf("start probe server: %w", err)
	}
	defer stopProbeServer(ctx, a.logger, ready, probeServer)
	if a.consumer, err = a.service.Start(ctx, a.bus); err != nil {
		return err
	}
	ready.SetReady(true)
	a.logger.Info("starting", "service", outcomesService)
	select {
	case <-ctx.Done():
	case err := <-probeServer.Errors():
		if err != nil {
			return fmt.Errorf("probe server stopped: %w", err)
		}
	}
	a.logger.Info("shutting down", "service", outcomesService)
	return nil
}

// close releases what connect opened, newest first.
func (a *outcomesApp) close(ctx context.Context) {
	if a.consumer != nil {
		a.consumer.Stop()
	}
	if a.bus != nil {
		a.bus.Close()
	}
	if a.pool != nil {
		a.pool.Close()
	}
	if a.telemetry != nil {
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serviceShutdownTimeout)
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
	if a.vault != nil {
		if err := a.vault.Close(); err != nil {
			a.logger.Error("failed to close vault client", "err", err)
		}
	}
}
