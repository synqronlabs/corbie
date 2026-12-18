// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/secrets"
	"corbie.sh/service/webhooks"
	"corbie.sh/store/postgres"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

// webhooksService names the command when it reads its secrets.
const webhooksService = "webhooks"

func webhooksCommand() Command {
	return Command{
		Name:    webhooksService,
		Summary: "deliver listeners' client notification events to their webhook subscriptions' endpoints",
		Run:     runWebhooks,
	}
}

// webhooksApp is everything the command opens before it delivers. close releases it newest first.
type webhooksApp struct {
	logger    *slog.Logger
	vault     *config.ManagedVaultClient
	provider  config.SecretProvider
	telemetry *telemetry.Provider
	pool      *pgxpool.Pool
	bus       *bus.Client
	service   *webhooks.Service
}

func runWebhooks(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(webhooksService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, webhooksService)
	}
	boot, err := config.LoadBootstrap()
	if err != nil {
		return fmt.Errorf("load bootstrap config: %w", err)
	}
	logger, err := telemetry.ConfigureDefaultLogger(env.Stdout, webhooksService, boot.Env, boot.LogLevel)
	if err != nil {
		return fmt.Errorf("configure logger: %w", err)
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	app := &webhooksApp{logger: logger}
	defer app.close(ctx)
	if err := app.connect(ctx, cfg, boot); err != nil {
		return err
	}
	return app.serve(ctx)
}

// connect opens Vault and the secret provider, resolves the database and NATS credentials, then
// opens telemetry, Postgres, the bus, and the service.
func (a *webhooksApp) connect(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	var err error
	if a.vault, err = config.NewManagedVaultClient(ctx, boot); err != nil {
		return fmt.Errorf("open vault client: %w", err)
	}
	if a.provider, err = config.NewRuntimeSecretProviderWithVaultClient(ctx, boot, a.vault.Client()); err != nil {
		return fmt.Errorf("open secret provider: %w", err)
	}
	if cfg.DB, err = config.ResolveDatabaseSecrets(ctx, a.provider, webhooksService, cfg.DB); err != nil {
		return fmt.Errorf("resolve database secrets: %w", err)
	}
	if cfg.NATS, err = config.ResolveNATSSecrets(ctx, a.provider, webhooksService, cfg.NATS); err != nil {
		return fmt.Errorf("resolve nats secrets: %w", err)
	}
	if a.telemetry, err = telemetry.Init(ctx, webhooksService, boot.Env, serviceOTLPEndpoint, telemetry.WithServiceVersion(Version())); err != nil {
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
	endpointSecrets, err := secrets.NewVaultTenantResourceSecretStore(a.vault.Client(), boot.Vault.MountPath)
	if err != nil {
		return fmt.Errorf("open webhook endpoint secret store: %w", err)
	}
	a.service, err = webhooks.New(webhooks.Options{
		Logger: a.logger, Store: db.New(a.pool), Secrets: endpointSecrets, Consumers: a.bus.JetStream(),
		ScriptHTTP: cfg.ScriptHTTP,
	})
	return err
}

// serve delivers and runs the probe endpoints until the context ends or the probe server fails.
func (a *webhooksApp) serve(ctx context.Context) error {
	ready := &probes.ReadyFlag{}
	probeServer, err := probes.StartServer(config.DefaultWebhooksProbeAddr, probes.Options{
		Logger: a.logger, Ready: ready.IsReady,
		Checks: []probes.Check{probes.Database(a.pool.Ping), probes.NATS(a.bus)},
	})
	if err != nil {
		return fmt.Errorf("start probe server: %w", err)
	}
	defer stopProbeServer(ctx, a.logger, ready, probeServer)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.service.Run(runCtx) }()
	ready.SetReady(true)
	a.logger.Info("starting", "service", webhooksService)
	var probeErr error
	select {
	case <-ctx.Done():
	case err := <-probeServer.Errors():
		if err != nil {
			probeErr = fmt.Errorf("probe server stopped: %w", err)
		}
	}
	a.logger.Info("shutting down", "service", webhooksService)
	cancel()
	return errors.Join(probeErr, <-done)
}

// close releases what connect opened, newest first.
func (a *webhooksApp) close(ctx context.Context) {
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
