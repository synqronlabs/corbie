package cli

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"corbie.sh/accept"
	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/ledger"
	"corbie.sh/mail/feedbacktoken"
	"corbie.sh/mail/srs"
	"corbie.sh/notify"
	routingruntime "corbie.sh/routing/runtime"
	"corbie.sh/rspamd"
	"corbie.sh/secrets"
	"corbie.sh/service/mta"
	"corbie.sh/store/postgres"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/spool"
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

// openMTA resolves configuration and connects each dependency, in the order mxRaven's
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
	if a.telemetry, err = telemetry.Init(ctx, mtaService, boot.Env, serviceOTLPEndpoint); err != nil {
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
	if err := client.VerifyStream(ctx, bus.SMTPEgressStreamName, bus.SMTPEgressSubjectPrefix+">", bus.SMTPEgressSmarthostSubject); err != nil {
		return fmt.Errorf("verify smtp egress stream: %w", err)
	}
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
	acceptor, err := a.newAcceptor(ctx, queries, boot, cfg, acceptCfg)
	if err != nil {
		return err
	}
	notifications, err := newMTANotifications(a.bus, queries, cfg.MailNotify)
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
	a.service, err = mta.New(ctx, a.logger, boot, a.provider, queries, a.bus, mtaCfg,
		mta.Acceptance{Config: acceptCfg, Acceptor: acceptor}, rspamdCfg, feedbackCfg, scripts, notifications)
	if err != nil {
		return fmt.Errorf("create smtp mta service: %w", err)
	}
	a.probeAddr = mtaCfg.Probes.Addr
	a.probeChecks, err = mtaReadinessChecks(a.pool, a.bus, a.service, acceptCfg, mtaCfg, rspamdCfg)
	return err
}

// newAcceptor opens the spool and builds the accept path: the signer with the platform's
// identity and the workspaces' DKIM keys, and pool choice over Postgres.
func (a *mtaApp) newAcceptor(ctx context.Context, queries *db.Queries, boot *config.Bootstrap, cfg *config.App, acceptCfg config.Accept) (*accept.Acceptor, error) {
	store, err := spool.Open(ctx, a.bus.JetStream())
	if err != nil {
		return nil, fmt.Errorf("open spool: %w", err)
	}
	keys, err := secrets.NewVaultDomainKeyStore(a.vault.Client(), boot.Vault.MountPath)
	if err != nil {
		return nil, fmt.Errorf("open domain key store: %w", err)
	}
	rewriter, err := newPlatformSRSRewriter(acceptCfg.PlatformSigning)
	if err != nil {
		return nil, err
	}
	oneClick, err := newOneClickSigner(cfg)
	if err != nil {
		return nil, err
	}
	signer, err := accept.NewMailSigner(accept.SignerConfig{
		Store: queries, Keys: keys, Forwarding: acceptCfg.PlatformSigning, SRS: rewriter, Feedback: oneClick,
	})
	if err != nil {
		return nil, fmt.Errorf("configure signer: %w", err)
	}
	acceptor, err := accept.New(ledger.SourceSMTPMTA, store, a.bus, queries, signer)
	if err != nil {
		return nil, fmt.Errorf("configure accept path: %w", err)
	}
	return acceptor, nil
}

// newPlatformSRSRewriter builds the SRS rewriter of forwarded mail from the platform's key ring:
// the active key signs, and every key verifies.
func newPlatformSRSRewriter(signing config.SMTPForwarding) (*srs.Rewriter, error) {
	var active []byte
	verification := make([][]byte, 0, len(signing.SRS.Keys))
	for _, key := range signing.SRS.Keys {
		if key.KID == signing.SRS.ActiveKID {
			active = []byte(key.Secret)
			continue
		}
		verification = append(verification, []byte(key.Secret))
	}
	if len(active) == 0 {
		return nil, fmt.Errorf("accept.platform_signing.srs: active kid %q is not configured", signing.SRS.ActiveKID)
	}
	rewriter, err := srs.New(signing.Domain, active, verification...)
	if err != nil {
		return nil, fmt.Errorf("configure SRS rewriter: %w", err)
	}
	return rewriter, nil
}

// newOneClickSigner returns the one-click unsubscribe signer when one-click is configured; without
// it, tasks carry no feedback token and no one-click headers.
func newOneClickSigner(cfg *config.App) (*feedbacktoken.Signer, error) {
	feedbackCfg, enabled, err := config.ResolveSMTPFeedbackProducer(cfg.Env, cfg.SMTPFeedback)
	if err != nil {
		return nil, fmt.Errorf("resolve smtp feedback producer: %w", err)
	}
	if !enabled {
		return nil, nil
	}
	oneClick := feedbackCfg.OneClick
	keys := make([]feedbacktoken.Key, 0, len(oneClick.Signing.Keys))
	for _, key := range oneClick.Signing.Keys {
		keys = append(keys, feedbacktoken.Key{KID: key.KID, Secret: key.Secret})
	}
	signer, err := feedbacktoken.NewSigner(feedbacktoken.Options{
		BaseURL: oneClick.BaseURL, TokenIssuer: oneClick.TokenIssuer, TokenAudience: oneClick.TokenAudience,
		TokenTTLSeconds: oneClick.TokenTTLSeconds, ActiveKID: oneClick.Signing.ActiveKID, Keys: keys,
	})
	if err != nil {
		return nil, fmt.Errorf("configure one-click signer: %w", err)
	}
	return signer, nil
}

// newMTANotifications builds the accepted-event producer: payloads with raw-message access, sent
// to listeners that have notifications enabled.
func newMTANotifications(client *bus.Client, queries *db.Queries, cfg config.MailNotify) (notify.ProducerOptions, error) {
	resolved, err := config.ResolveMailNotify(cfg)
	if err != nil {
		return notify.ProducerOptions{}, fmt.Errorf("resolve mail notification config: %w", err)
	}
	builder, err := notify.BuilderFromConfig(resolved, "")
	if err != nil {
		return notify.ProducerOptions{}, fmt.Errorf("create mail notification payload builder: %w", err)
	}
	publisher, err := notify.NewPublisher(client, func(ctx context.Context, tenantID, listenerID string) (bool, error) {
		tenant, err := uuid.Parse(tenantID)
		if err != nil {
			return false, err
		}
		listener, err := uuid.Parse(listenerID)
		if err != nil {
			return false, err
		}
		return queries.GetListenerNotificationsEnabled(ctx, db.GetListenerNotificationsEnabledParams{TenantID: tenant, ID: listener})
	})
	if err != nil {
		return notify.ProducerOptions{}, fmt.Errorf("create mail notification publisher: %w", err)
	}
	return notify.ProducerOptions{Builder: builder, Publisher: publisher}, nil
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
