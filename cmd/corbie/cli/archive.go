// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/ledger"
	"corbie.sh/secrets"
	"corbie.sh/service/archive"
	"corbie.sh/store/postgres"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/spool"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

// archiveService names the command when it reads its secrets.
const archiveService = "archive"

func archiveCommand() Command {
	return Command{
		Name:    archiveService,
		Summary: "upload inbound mail to workspaces' object storage",
		Run:     runArchive,
	}
}

// archiveApp is everything the command opens before it consumes. close releases it newest first.
type archiveApp struct {
	logger      *slog.Logger
	vault       *config.ManagedVaultClient
	provider    config.SecretProvider
	telemetry   *telemetry.Provider
	pool        *pgxpool.Pool
	bus         *bus.Client
	service     *archive.Service
	consumer    jetstream.ConsumeContext
	probeAddr   string
	probeChecks []probes.Check
}

func runArchive(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(archiveService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, archiveService)
	}
	boot, err := config.LoadBootstrap()
	if err != nil {
		return fmt.Errorf("load bootstrap config: %w", err)
	}
	logger, err := telemetry.ConfigureDefaultLogger(env.Stdout, archiveService, boot.Env, boot.LogLevel)
	if err != nil {
		return fmt.Errorf("configure logger: %w", err)
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	app := &archiveApp{logger: logger}
	defer app.close(ctx)
	if err := app.connect(ctx, cfg, boot); err != nil {
		return err
	}
	return app.serve(ctx)
}

// connect opens Vault and the secret provider, resolves the secrets, then opens telemetry,
// Postgres, the bus, and the service.
func (a *archiveApp) connect(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	var err error
	if a.vault, err = config.NewManagedVaultClient(ctx, boot); err != nil {
		return fmt.Errorf("open vault client: %w", err)
	}
	if a.provider, err = config.NewRuntimeSecretProviderWithVaultClient(ctx, boot, a.vault.Client()); err != nil {
		return fmt.Errorf("open secret provider: %w", err)
	}
	if err := resolveArchiveSecrets(ctx, a.provider, cfg); err != nil {
		return err
	}
	if a.telemetry, err = telemetry.Init(ctx, archiveService, boot.Env, serviceOTLPEndpoint, telemetry.WithServiceVersion(Version())); err != nil {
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
	if err := a.bus.VerifyStream(ctx, bus.S3EgressStreamName, bus.S3EgressSubject); err != nil {
		return fmt.Errorf("verify s3 egress stream: %w", err)
	}
	if err := ledger.VerifyStream(ctx, a.bus); err != nil {
		return fmt.Errorf("verify mail ledger stream: %w", err)
	}
	return a.openService(ctx, cfg, boot)
}

// resolveArchiveSecrets fills in the credentials every dependency authenticates with, and the
// notification signing keys.
func resolveArchiveSecrets(ctx context.Context, provider config.SecretProvider, cfg *config.App) error {
	var err error
	if cfg.DB, err = config.ResolveDatabaseSecrets(ctx, provider, archiveService, cfg.DB); err != nil {
		return fmt.Errorf("resolve database secrets: %w", err)
	}
	if cfg.NATS, err = config.ResolveNATSSecrets(ctx, provider, archiveService, cfg.NATS); err != nil {
		return fmt.Errorf("resolve nats secrets: %w", err)
	}
	if cfg.MailNotify, err = config.ResolveMailNotifySecrets(ctx, provider, archiveService, cfg.MailNotify); err != nil {
		return fmt.Errorf("resolve mail notification secrets: %w", err)
	}
	return nil
}

// openService clears the scratch directory, then builds the service over the spool, the
// workspaces' storage credentials, and the client notifications.
func (a *archiveApp) openService(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	archiveCfg, err := config.ResolveS3Egress(cfg.S3Egress)
	if err != nil {
		return fmt.Errorf("resolve s3 egress config: %w", err)
	}
	// A copy left by a worker that stopped mid-upload belongs to a task that will be delivered
	// again, so the directory starts empty.
	if err := os.RemoveAll(archiveCfg.ScratchDir); err != nil {
		return fmt.Errorf("clear scratch directory: %w", err)
	}
	if err := os.MkdirAll(archiveCfg.ScratchDir, 0o700); err != nil {
		return fmt.Errorf("create scratch directory: %w", err)
	}
	store, err := spool.Open(ctx, a.bus.JetStream())
	if err != nil {
		return fmt.Errorf("open spool: %w", err)
	}
	storageSecrets, err := secrets.NewVaultTenantResourceSecretStore(a.vault.Client(), boot.Vault.MountPath)
	if err != nil {
		return fmt.Errorf("open storage secret store: %w", err)
	}
	queries := db.New(a.pool)
	notifications, err := newAcceptedNotifications(a.bus, queries, cfg.MailNotify)
	if err != nil {
		return err
	}
	if a.service, err = archive.New(archive.Options{
		Config: archiveCfg, Logger: a.logger, Messaging: a.bus, Queries: queries, Secrets: storageSecrets,
		Messages: store, Notifications: notifications.Publisher,
	}); err != nil {
		return err
	}
	a.probeAddr = archiveCfg.Probes.Addr
	a.probeChecks = []probes.Check{
		probes.Database(a.pool.Ping),
		probes.NATS(a.bus),
		probes.Directory("scratch", archiveCfg.ScratchDir),
		probes.Named("consumer", func(context.Context) error { return a.bus.ConsumerHealth() }),
	}
	return nil
}

// serve consumes archive tasks and runs the probe endpoints until the context ends or the probe
// server fails.
func (a *archiveApp) serve(ctx context.Context) error {
	ready := &probes.ReadyFlag{}
	probeServer, err := probes.StartServer(a.probeAddr, probes.Options{Logger: a.logger, Ready: ready.IsReady, Checks: a.probeChecks})
	if err != nil {
		return fmt.Errorf("start probe server: %w", err)
	}
	defer stopProbeServer(ctx, a.logger, ready, probeServer)
	if a.consumer, err = a.service.Start(ctx); err != nil {
		return err
	}
	ready.SetReady(true)
	a.logger.Info("starting", "service", archiveService)
	select {
	case <-ctx.Done():
	case err := <-probeServer.Errors():
		if err != nil {
			return fmt.Errorf("probe server stopped: %w", err)
		}
	}
	a.logger.Info("shutting down", "service", archiveService)
	return nil
}

// close releases what connect opened, newest first.
func (a *archiveApp) close(ctx context.Context) {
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
