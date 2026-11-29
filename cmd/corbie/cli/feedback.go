package cli

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/rspamd"
	"corbie.sh/service/feedback"
	"corbie.sh/store/postgres"
	db "corbie.sh/store/postgres/gen"
	pgmigrations "corbie.sh/store/postgres/migrations"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

// feedbackService names the command when it reads its secrets.
const feedbackService = "feedback"

// feedbackOneClickSigningLabel names the one-click signing ring in configuration and in a secret
// resolution failure.
const feedbackOneClickSigningLabel = "smtp_feedback.one_click.signing"

func feedbackCommand() Command {
	return Command{
		Name:    feedbackService,
		Summary: "ingest DSN/ARF feedback and one-click unsubscribes",
		Run:     runFeedback,
	}
}

// feedbackApp is everything the command opens before it serves. close releases it in the reverse
// order of opening; each failure is logged, because the command is stopping either way.
type feedbackApp struct {
	logger    *slog.Logger
	provider  config.SecretProvider
	telemetry *telemetry.Provider
	pool      *pgxpool.Pool
	bus       *bus.Client
	evidence  feedbackEvidence
	service   *feedback.Service
}

// feedbackEvidence is the ClickHouse learning-evidence store's lifecycle. The feedback package
// keeps the store type unexported and takes the value itself, so the command keeps these instead.
type feedbackEvidence struct {
	ping   func(context.Context) error
	verify func(context.Context) error
	close  func() error
}

// feedbackServiceInput is what building the service needs from the open dependencies.
type feedbackServiceInput struct {
	logger   *slog.Logger
	provider config.SecretProvider
	cfg      *config.App
	pool     *pgxpool.Pool
	bus      *bus.Client
}

func runFeedback(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(feedbackService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, feedbackService)
	}

	app, err := openFeedback(ctx, env)
	if err != nil {
		return err
	}
	defer app.close(ctx)
	return app.serve(ctx)
}

// openFeedback resolves configuration and connects each dependency, in the order mxRaven's
// cmd/smtp-feedback opened them. A failure closes what was already opened.
func openFeedback(ctx context.Context, env Env) (*feedbackApp, error) {
	boot, err := config.LoadBootstrap()
	if err != nil {
		return nil, fmt.Errorf("load bootstrap config: %w", err)
	}
	logger, err := telemetry.ConfigureDefaultLogger(env.Stdout, feedbackService, boot.Env, boot.LogLevel)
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
	app := &feedbackApp{logger: logger, provider: provider}
	if err := app.connect(ctx, cfg, boot); err != nil {
		app.close(ctx)
		return nil, err
	}
	return app, nil
}

// connect resolves the secrets, then opens telemetry, Postgres, the bus, and the service.
func (a *feedbackApp) connect(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	if err := resolveFeedbackSecrets(ctx, a.provider, cfg); err != nil {
		return err
	}
	var err error
	if a.telemetry, err = telemetry.Init(ctx, feedbackService, boot.Env, ledgerWriterOTLPEndpoint); err != nil {
		return fmt.Errorf("init telemetry: %w", err)
	}
	if a.pool, err = postgres.New(ctx, cfg.DB); err != nil {
		return fmt.Errorf("open postgres pool: %w", err)
	}
	if err := verifyFeedbackSchema(ctx, a.pool); err != nil {
		return err
	}
	if a.bus, err = bus.Connect(cfg.NATS.ConnectionConfig(cfg.Env)); err != nil {
		return fmt.Errorf("connect to nats: %w", err)
	}
	a.service, a.evidence, err = openFeedbackService(ctx, feedbackServiceInput{
		logger:   a.logger,
		provider: a.provider,
		cfg:      cfg,
		pool:     a.pool,
		bus:      a.bus,
	})
	if err != nil {
		return err
	}
	return nil
}

// resolveFeedbackSecrets fills in the credentials every dependency authenticates with, including
// the one-click signing keys the signer needs in clear.
func resolveFeedbackSecrets(ctx context.Context, provider config.SecretProvider, cfg *config.App) error {
	var err error
	cfg.DB, err = config.ResolveDatabaseSecrets(ctx, provider, feedbackService, cfg.DB)
	if err != nil {
		return fmt.Errorf("resolve database secrets: %w", err)
	}
	cfg.NATS, err = config.ResolveNATSSecrets(ctx, provider, feedbackService, cfg.NATS)
	if err != nil {
		return fmt.Errorf("resolve nats secrets: %w", err)
	}
	cfg.ClickHouse, err = config.ResolveClickHouseSecrets(ctx, provider, feedbackService, cfg.ClickHouse)
	if err != nil {
		return fmt.Errorf("resolve clickhouse secrets: %w", err)
	}
	cfg.ClickHouse, err = config.ResolveClickHouse(cfg.ClickHouse)
	if err != nil {
		return fmt.Errorf("resolve clickhouse: %w", err)
	}
	cfg.SMTPFeedback.OneClick.Signing, err = config.ResolveHMACKeyRingSecrets(ctx, provider, feedbackService, feedbackOneClickSigningLabel, cfg.SMTPFeedback.OneClick.Signing)
	if err != nil {
		return fmt.Errorf("resolve one-click signing secrets: %w", err)
	}
	return nil
}

// verifyFeedbackSchema checks the schema version this binary needs instead of migrating it: only
// corbie migrate writes the schema.
func verifyFeedbackSchema(ctx context.Context, pool *pgxpool.Pool) error {
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()
	if err := pgmigrations.Verify(ctx, db); err != nil {
		return fmt.Errorf("postgres schema is not ready: %w", err)
	}
	return nil
}

// openFeedbackService opens the ClickHouse learning-evidence store, then the service itself.
func openFeedbackService(ctx context.Context, in feedbackServiceInput) (*feedback.Service, feedbackEvidence, error) {
	evidence, err := feedback.NewClickHouseLearningEvidenceStore(in.cfg.ClickHouse.DSN, in.cfg.ClickHouse)
	if err != nil {
		return nil, feedbackEvidence{}, fmt.Errorf("open clickhouse learning evidence store: %w", err)
	}
	lifecycle := feedbackEvidence{ping: evidence.Ping, verify: evidence.VerifySchema, close: evidence.Close}
	if err := lifecycle.ping(ctx); err != nil {
		return nil, lifecycle, fmt.Errorf("ping clickhouse learning evidence store: %w", err)
	}
	if err := lifecycle.verify(ctx); err != nil {
		return nil, lifecycle, fmt.Errorf("clickhouse schema is not ready: %w", err)
	}
	feedbackCfg, err := config.ResolveSMTPFeedbackForEnv(in.cfg.Env, in.cfg.SMTPFeedback)
	if err != nil {
		return nil, lifecycle, fmt.Errorf("resolve smtp feedback: %w", err)
	}
	learner, rspamdPing, err := newFeedbackLearner(ctx, in.provider, in.cfg)
	if err != nil {
		return nil, lifecycle, err
	}
	svc, err := feedback.New(feedback.Options{
		Config:          feedbackCfg,
		Env:             in.cfg.Env,
		Logger:          in.logger,
		Queries:         db.New(in.pool),
		Messaging:       in.bus,
		Learner:         learner,
		Evidence:        evidence,
		ReadinessChecks: feedbackReadinessChecks(in.pool, in.bus, lifecycle.ping, rspamdPing),
	})
	if err != nil {
		return nil, lifecycle, fmt.Errorf("create smtp feedback service: %w", err)
	}
	return svc, lifecycle, nil
}

// feedbackReadinessChecks names the dependencies the service reports in its own /readyz: Postgres,
// the bus, ClickHouse, and the Rspamd controller when learning is on.
func feedbackReadinessChecks(pool *pgxpool.Pool, client *bus.Client, evidencePing, rspamdPing func(context.Context) error) []probes.Check {
	checks := []probes.Check{
		probes.Database(pool.Ping),
		probes.NATS(client),
		probes.Named("clickhouse", evidencePing),
	}
	if rspamdPing != nil {
		checks = append(checks, probes.Named("rspamd", rspamdPing))
	}
	return checks
}

// newFeedbackLearner builds the Rspamd learning bridge when the controller is enabled, with the
// readiness check that goes with it.
func newFeedbackLearner(ctx context.Context, provider config.SecretProvider, cfg *config.App) (*feedback.RspamdLearningBridge, func(context.Context) error, error) {
	rspamdCfg, err := config.ResolveRspamd(cfg.Rspamd)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve rspamd: %w", err)
	}
	if !rspamdCfg.Enabled {
		return nil, nil, nil
	}
	if rspamdCfg, err = config.ResolveRspamdSecrets(ctx, provider, feedbackService, rspamdCfg); err != nil {
		return nil, nil, fmt.Errorf("resolve rspamd secrets: %w", err)
	}
	client, err := rspamd.New(rspamd.Config{
		Addr:               rspamdCfg.Addr,
		ControllerAddr:     rspamdCfg.ControllerAddr,
		Timeout:            time.Duration(rspamdCfg.TimeoutSeconds) * time.Second,
		TLSCAFile:          rspamdCfg.TLSCAFile,
		ControllerPassword: rspamdCfg.ControllerPassword,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("configure rspamd learning client: %w", err)
	}
	return feedback.NewRspamdLearningBridge(client), client.PingController, nil
}

// serve runs the feedback service's HTTP endpoints and consumers until the context ends.
func (a *feedbackApp) serve(ctx context.Context) error {
	a.logger.Info("starting", "service", feedbackService)
	if err := a.service.ListenAndServe(ctx); err != nil {
		return fmt.Errorf("smtp feedback service stopped: %w", err)
	}
	a.logger.Info("shutting down", "service", feedbackService)
	return nil
}

// close releases what connect opened, newest first.
func (a *feedbackApp) close(ctx context.Context) {
	if a == nil {
		return
	}
	if a.evidence.close != nil {
		if err := a.evidence.close(); err != nil {
			a.logger.Error("failed to close clickhouse learning evidence store", "err", err)
		}
	}
	if a.bus != nil {
		a.bus.Close()
	}
	if a.pool != nil {
		a.pool.Close()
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
