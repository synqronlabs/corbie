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
	ravenserver "github.com/synqronlabs/raven/server"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/ledger"
	routingruntime "corbie.sh/routing/runtime"
	"corbie.sh/service/submission"
	"corbie.sh/store/postgres"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

// submissionService names the command when it reads its secrets.
const submissionService = "submission"

func submissionCommand() Command {
	return Command{
		Name:    submissionService,
		Summary: "accept mail from authenticated clients on port 587",
		Run:     runSubmission,
	}
}

// submissionApp is everything the command opens before it serves. close releases it in the reverse
// order of opening; each failure is logged, because the command is stopping either way.
type submissionApp struct {
	logger       *slog.Logger
	vault        *config.ManagedVaultClient
	provider     config.SecretProvider
	telemetry    *telemetry.Provider
	pool         *pgxpool.Pool
	bus          *bus.Client
	closeScripts func()
	service      *submission.Service
	probeChecks  []probes.Check
	probeAddr    string
}

func runSubmission(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(submissionService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, submissionService)
	}
	app, err := openSubmission(ctx, env)
	if err != nil {
		return err
	}
	defer app.close(ctx)
	return app.serve(ctx)
}

// openSubmission resolves configuration and connects each dependency, in the order Corbie's
// cmd/smtp-submission opened them. A failure closes what was already opened.
func openSubmission(ctx context.Context, env Env) (*submissionApp, error) {
	boot, err := config.LoadBootstrap()
	if err != nil {
		return nil, fmt.Errorf("load bootstrap config: %w", err)
	}
	logger, err := telemetry.ConfigureDefaultLogger(env.Stdout, submissionService, boot.Env, boot.LogLevel)
	if err != nil {
		return nil, fmt.Errorf("configure logger: %w", err)
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	app := &submissionApp{logger: logger}
	if err := app.connect(ctx, cfg, boot); err != nil {
		app.close(ctx)
		return nil, err
	}
	return app, nil
}

// connect opens Vault and the secret provider, resolves the secrets, then opens telemetry,
// Postgres, the bus, and the service.
func (a *submissionApp) connect(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	var err error
	if a.vault, err = config.NewManagedVaultClient(ctx, boot); err != nil {
		return fmt.Errorf("open vault client: %w", err)
	}
	if a.provider, err = config.NewRuntimeSecretProviderWithVaultClient(ctx, boot, a.vault.Client()); err != nil {
		return fmt.Errorf("open secret provider: %w", err)
	}
	if err := resolveSubmissionSecrets(ctx, a.provider, cfg); err != nil {
		return err
	}
	if a.telemetry, err = telemetry.Init(ctx, submissionService, boot.Env, serviceOTLPEndpoint, telemetry.WithServiceVersion(Version())); err != nil {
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
	// Pool streams, relays' included, are created by reconciliation as pools appear, so none is
	// verified here; a task for a pool without a stream fails at publication, and the client retries.
	if err := ledger.VerifyStream(ctx, a.bus); err != nil {
		return fmt.Errorf("verify mail ledger stream: %w", err)
	}
	return a.openService(ctx, cfg, boot)
}

// resolveSubmissionSecrets fills in the credentials every dependency authenticates with, the
// listener's Valkey passwords, the platform signing keys, and the notification and one-click
// signing keys.
func resolveSubmissionSecrets(ctx context.Context, provider config.SecretProvider, cfg *config.App) error {
	var err error
	if cfg.DB, err = config.ResolveDatabaseSecrets(ctx, provider, submissionService, cfg.DB); err != nil {
		return fmt.Errorf("resolve database secrets: %w", err)
	}
	if cfg.NATS, err = config.ResolveNATSSecrets(ctx, provider, submissionService, cfg.NATS); err != nil {
		return fmt.Errorf("resolve nats secrets: %w", err)
	}
	if cfg.SMTPSubmission, err = config.ResolveSMTPSubmissionSecrets(ctx, provider, submissionService, cfg.SMTPSubmission); err != nil {
		return fmt.Errorf("resolve smtp submission secrets: %w", err)
	}
	if cfg.MailNotify, err = config.ResolveMailNotifySecrets(ctx, provider, submissionService, cfg.MailNotify); err != nil {
		return fmt.Errorf("resolve mail notification secrets: %w", err)
	}
	if cfg.Accept, err = config.ResolveAcceptSecrets(ctx, provider, submissionService, cfg.Accept); err != nil {
		return fmt.Errorf("resolve accept secrets: %w", err)
	}
	if cfg.SMTPFeedback.OneClick.BaseURL != "" || len(cfg.SMTPFeedback.OneClick.Signing.Keys) > 0 {
		cfg.SMTPFeedback.OneClick.Signing, err = config.ResolveHMACKeyRingSecrets(ctx, provider, submissionService, feedbackOneClickSigningLabel, cfg.SMTPFeedback.OneClick.Signing)
		if err != nil {
			return fmt.Errorf("resolve one-click signing secrets: %w", err)
		}
	}
	return nil
}

// openService builds the accept path, the notifications, and the routing scripts, then the
// service.
func (a *submissionApp) openService(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	queries := db.New(a.pool)
	acceptCfg, err := config.ResolveAccept(cfg.Accept)
	if err != nil {
		return fmt.Errorf("resolve accept config: %w", err)
	}
	deps := acceptorDeps{bus: a.bus, vault: a.vault, mountPath: boot.Vault.MountPath, queries: queries}
	acceptor, err := deps.newAcceptor(ctx, ledger.SourceSMTPSubmission, cfg, acceptCfg)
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
	submissionCfg, err := config.ResolveSMTPSubmission(cfg.SMTPSubmission)
	if err != nil {
		return fmt.Errorf("resolve smtp submission config: %w", err)
	}
	a.service, err = submission.New(ctx, submission.Options{
		Logger:        a.logger,
		Bootstrap:     boot,
		Secrets:       a.provider,
		Queries:       queries,
		Messaging:     a.bus,
		Listener:      submissionCfg,
		Acceptance:    submission.Acceptance{Config: acceptCfg, Acceptor: acceptor},
		Scripts:       scripts,
		Notifications: notifications,
	})
	if err != nil {
		return fmt.Errorf("create smtp submission service: %w", err)
	}
	a.probeAddr = submissionCfg.Probes.Addr
	a.probeChecks = submissionReadinessChecks(a.pool, a.bus, a.service, acceptCfg, submissionCfg)
	return nil
}

// submissionReadinessChecks names what /readyz checks: Postgres, the bus, the scratch volume, and
// the reputation throttle and source-abuse backends when they are on.
func submissionReadinessChecks(pool *pgxpool.Pool, client *bus.Client, svc *submission.Service, acceptCfg config.Accept, submissionCfg config.SMTPSubmission) []probes.Check {
	checks := []probes.Check{
		probes.Database(pool.Ping),
		probes.NATS(client),
		probes.Directory("scratch", acceptCfg.Scratch.Dir),
	}
	if submissionCfg.ReputationThrottle.Enabled {
		checks = append(checks, probes.Named("reputation_throttle", svc.ReputationThrottleReadinessCheck))
	}
	if submissionCfg.SourceAbuse.Enabled {
		checks = append(checks, probes.Named("source_abuse", svc.SourceAbuseReadinessCheck))
	}
	return checks
}

// serve runs the listener and the probe endpoints until the context ends or either fails.
func (a *submissionApp) serve(ctx context.Context) error {
	ready := &probes.ReadyFlag{}
	probeServer, err := probes.StartServer(a.probeAddr, probes.Options{Logger: a.logger, Ready: ready.IsReady, Checks: a.probeChecks})
	if err != nil {
		return fmt.Errorf("start probe server: %w", err)
	}
	defer stopProbeServer(ctx, a.logger, ready, probeServer)
	served := make(chan error, 1)
	go func() { served <- a.service.ListenAndServe(ctx) }()
	ready.SetReady(true)
	a.logger.Info("starting", "service", submissionService)
	select {
	case err := <-served:
		if err != nil && !errors.Is(err, ravenserver.ErrServerClosed) {
			return fmt.Errorf("smtp submission stopped: %w", err)
		}
	case err := <-probeServer.Errors():
		if err != nil {
			return fmt.Errorf("probe server stopped: %w", err)
		}
	}
	a.logger.Info("shutting down", "service", submissionService)
	return nil
}

// close releases what connect opened, newest first.
func (a *submissionApp) close(ctx context.Context) {
	if a == nil {
		return
	}
	if a.service != nil {
		if err := a.service.Close(); err != nil {
			a.logger.Error("failed to close smtp submission service", "err", err)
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
