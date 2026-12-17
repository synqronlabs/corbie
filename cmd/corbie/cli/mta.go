// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/ledger"
	routingruntime "corbie.sh/routing/runtime"
	"corbie.sh/rspamd"
	"corbie.sh/service/mta"
	"corbie.sh/store/postgres"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

// mtaService names the command when it reads its secrets.
const mtaService = "mta"

func mtaCommand() Command {
	return Command{
		Name:    mtaService,
		Summary: "accept inbound mail on port 25",
		Run:     runMTA,
	}
}

// mtaApp is everything the command opens before it serves. close releases it in the reverse order
// of opening; each failure is logged, because the command is stopping either way.
type mtaApp struct {
	logger       *slog.Logger
	vault        *config.ManagedVaultClient
	provider     config.SecretProvider
	telemetry    *telemetry.Provider
	pool         *pgxpool.Pool
	bus          *bus.Client
	closeScripts func()
	service      *mta.Service
	probeChecks  []probes.Check
	probeAddr    string
}

func runMTA(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(mtaService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, mtaService)
	}
	app, err := openMTA(ctx, env)
	if err != nil {
		return err
	}
	defer app.close(ctx)
	return app.serve(ctx)
}

// openMTA resolves configuration and connects each dependency, in the order Corbie's
// cmd/smtp-mta opened them. A failure closes what was already opened.
func openMTA(ctx context.Context, env Env) (*mtaApp, error) {
	boot, err := config.LoadBootstrap()
	if err != nil {
		return nil, fmt.Errorf("load bootstrap config: %w", err)
	}
	logger, err := telemetry.ConfigureDefaultLogger(env.Stdout, mtaService, boot.Env, boot.LogLevel)
	if err != nil {
		return nil, fmt.Errorf("configure logger: %w", err)
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	app := &mtaApp{logger: logger}
	if err := app.connect(ctx, cfg, boot); err != nil {
		app.close(ctx)
		return nil, err
	}
	return app, nil
}

// connect opens Vault and the secret provider, resolves the secrets, then opens telemetry,
// Postgres, the bus, and the service.
func (a *mtaApp) connect(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	var err error
	if a.vault, err = config.NewManagedVaultClient(ctx, boot); err != nil {
		return fmt.Errorf("open vault client: %w", err)
	}
	if a.provider, err = config.NewRuntimeSecretProviderWithVaultClient(ctx, boot, a.vault.Client()); err != nil {
		return fmt.Errorf("open secret provider: %w", err)
	}
	if err := resolveMTASecrets(ctx, a.provider, cfg); err != nil {
		return err
	}
	if a.telemetry, err = telemetry.Init(ctx, mtaService, boot.Env, serviceOTLPEndpoint, telemetry.WithServiceVersion(Version())); err != nil {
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
	if err := verifyMTAStreams(ctx, a.bus, cfg); err != nil {
		return err
	}
	return a.openService(ctx, cfg, boot)
}

// resolveMTASecrets fills in the credentials every dependency authenticates with, the platform
// signing keys, and the notification and one-click signing keys.
func resolveMTASecrets(ctx context.Context, provider config.SecretProvider, cfg *config.App) error {
	var err error
	if cfg.DB, err = config.ResolveDatabaseSecrets(ctx, provider, mtaService, cfg.DB); err != nil {
		return fmt.Errorf("resolve database secrets: %w", err)
	}
	if cfg.NATS, err = config.ResolveNATSSecrets(ctx, provider, mtaService, cfg.NATS); err != nil {
		return fmt.Errorf("resolve nats secrets: %w", err)
	}
	if cfg.SMTPMTA, err = config.ResolveSMTPMTASecrets(ctx, provider, mtaService, cfg.SMTPMTA); err != nil {
		return fmt.Errorf("resolve smtp mta secrets: %w", err)
	}
	if cfg.MailNotify, err = config.ResolveMailNotifySecrets(ctx, provider, mtaService, cfg.MailNotify); err != nil {
		return fmt.Errorf("resolve mail notification secrets: %w", err)
	}
	if cfg.Accept, err = config.ResolveAcceptSecrets(ctx, provider, mtaService, cfg.Accept); err != nil {
		return fmt.Errorf("resolve accept secrets: %w", err)
	}
	if cfg.SMTPFeedback.OneClick.BaseURL != "" || len(cfg.SMTPFeedback.OneClick.Signing.Keys) > 0 {
		cfg.SMTPFeedback.OneClick.Signing, err = config.ResolveHMACKeyRingSecrets(ctx, provider, mtaService, feedbackOneClickSigningLabel, cfg.SMTPFeedback.OneClick.Signing)
		if err != nil {
			return fmt.Errorf("resolve one-click signing secrets: %w", err)
		}
	}
	return nil
}

// verifyMTAStreams checks that the streams mta publishes to exist: tasks, archive tasks, the
// ledger, and raw feedback reports. corbie nats bootstrap creates them.
func verifyMTAStreams(ctx context.Context, client *bus.Client, cfg *config.App) error {
	// Pool streams, relays' included, are created by reconciliation as pools appear, so none is
	// verified here; a task for a pool without a stream fails at publication, and the client retries.
	if err := client.VerifyStream(ctx, bus.S3EgressStreamName, bus.S3EgressSubject); err != nil {
		return fmt.Errorf("verify s3 egress stream: %w", err)
	}
	if err := ledger.VerifyStream(ctx, client); err != nil {
		return fmt.Errorf("verify mail ledger stream: %w", err)
	}
	feedbackCfg := config.ResolveSMTPFeedbackIngress(cfg.SMTPFeedback)
	if err := client.VerifyStream(ctx, feedbackCfg.StreamName, feedbackCfg.RawSubject); err != nil {
		return fmt.Errorf("verify smtp feedback stream: %w", err)
	}
	return nil
}

// openService builds the accept path, the notifications, and the routing scripts, then the
// service.
func (a *mtaApp) openService(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	queries := db.New(a.pool)
	acceptCfg, err := config.ResolveAccept(cfg.Accept)
	if err != nil {
		return fmt.Errorf("resolve accept config: %w", err)
	}
	deps := acceptorDeps{bus: a.bus, vault: a.vault, mountPath: boot.Vault.MountPath, queries: queries}
	acceptor, err := deps.newAcceptor(ctx, ledger.SourceSMTPMTA, cfg, acceptCfg)
	if err != nil {
		return err
	}
	notifications, err := newAcceptedNotifications(a.bus, queries, cfg.MailNotify)
	if err != nil {
		return err
	}
	scripts, closeScripts, err := routingruntime.NewForService(ctx, a.logger, queries, a.vault.Client(), boot.Vault.MountPath, cfg.ScriptHTTP)
	if err != nil {
		return fmt.Errorf("start routing script runtime: %w", err)
	}
	a.closeScripts = closeScripts
	mtaCfg, err := config.ResolveSMTPMTA(cfg.SMTPMTA)
	if err != nil {
		return fmt.Errorf("resolve smtp mta config: %w", err)
	}
	rspamdCfg, err := config.ResolveRspamd(cfg.Rspamd)
	if err != nil {
		return fmt.Errorf("resolve rspamd config: %w", err)
	}
	feedbackCfg := config.ResolveSMTPFeedbackIngress(cfg.SMTPFeedback)
	a.service, err = mta.New(ctx, mta.Options{
		Logger:        a.logger,
		Bootstrap:     boot,
		Secrets:       a.provider,
		Queries:       queries,
		Publisher:     a.bus,
		Listener:      mtaCfg,
		Acceptance:    mta.Acceptance{Config: acceptCfg, Acceptor: acceptor},
		Rspamd:        rspamdCfg,
		Feedback:      feedbackCfg,
		Scripts:       scripts,
		Notifications: notifications,
	})
	if err != nil {
		return fmt.Errorf("create smtp mta service: %w", err)
	}
	a.probeAddr = mtaCfg.Probes.Addr
	a.probeChecks, err = mtaReadinessChecks(a.pool, a.bus, a.service, acceptCfg, mtaCfg, rspamdCfg)
	return err
}

// mtaReadinessChecks names what /readyz checks: Postgres, the bus, the scratch volume, the rate
// limiter when it is on, and Rspamd when scanning is on.
func mtaReadinessChecks(pool *pgxpool.Pool, client *bus.Client, svc *mta.Service, acceptCfg config.Accept, mtaCfg config.SMTPMTA, rspamdCfg config.Rspamd) ([]probes.Check, error) {
	checks := []probes.Check{
		probes.Database(pool.Ping),
		probes.NATS(client),
		probes.Directory("scratch", acceptCfg.Scratch.Dir),
	}
	if mtaCfg.RateLimits.Enabled {
		checks = append(checks, probes.Named("rate_limiter", svc.RateLimitReadinessCheck))
	}
	if !rspamdCfg.Enabled {
		return checks, nil
	}
	scanner, err := rspamd.New(rspamd.Config{
		Addr: rspamdCfg.Addr, ControllerAddr: rspamdCfg.ControllerAddr,
		Timeout: time.Duration(rspamdCfg.TimeoutSeconds) * time.Second, TLSCAFile: rspamdCfg.TLSCAFile,
	})
	if err != nil {
		return nil, fmt.Errorf("configure rspamd probe client: %w", err)
	}
	return append(checks, probes.Named("rspamd", scanner.PingProxy)), nil
}

// serve runs the listener and the probe endpoints until the context ends or either fails.
func (a *mtaApp) serve(ctx context.Context) error {
	ready := &probes.ReadyFlag{}
	probeServer, err := probes.StartServer(a.probeAddr, probes.Options{Logger: a.logger, Ready: ready.IsReady, Checks: a.probeChecks})
	if err != nil {
		return fmt.Errorf("start probe server: %w", err)
	}
	defer stopProbeServer(ctx, a.logger, ready, probeServer)
	served := make(chan error, 1)
	go func() { served <- a.service.ListenAndServe(ctx) }()
	ready.SetReady(true)
	a.logger.Info("starting", "service", mtaService)
	select {
	case err := <-served:
		if err != nil {
			return fmt.Errorf("smtp mta stopped: %w", err)
		}
	case err := <-probeServer.Errors():
		if err != nil {
			return fmt.Errorf("probe server stopped: %w", err)
		}
	}
	a.logger.Info("shutting down", "service", mtaService)
	return nil
}

// close releases what connect opened, newest first.
func (a *mtaApp) close(ctx context.Context) {
	if a == nil {
		return
	}
	if a.service != nil {
		if err := a.service.Close(); err != nil {
			a.logger.Error("failed to close smtp mta service", "err", err)
		}
	}
	if a.closeScripts != nil {
		a.closeScripts()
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
