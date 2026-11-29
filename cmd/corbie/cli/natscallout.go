package cli

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"corbie.sh/bus"
	"corbie.sh/bus/natskeys"
	"corbie.sh/config"
	"corbie.sh/service/natscallout"
	"corbie.sh/store/postgres"
	db "corbie.sh/store/postgres/gen"
	pgmigrations "corbie.sh/store/postgres/migrations"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

const (
	// natscalloutService names the command when it reads its secrets.
	natscalloutService = "natscallout"

	// authCalloutSubject is the server's authorization hand-off subject. Publishing to it is
	// denied for every other user, so only the server can provoke a verdict.
	authCalloutSubject = "$SYS.REQ.USER.AUTH"

	// serverXKeyHeader carries the server's public curve key on a sealed request. The NATS server
	// defines it.
	serverXKeyHeader = "Nats-Server-Xkey"
)

func natscalloutCommand() Command {
	return Command{
		Name:    natscalloutService,
		Summary: "authenticate client notification connections on the client NATS tier",
		Run:     runNatscallout,
	}
}

// natscalloutApp is everything the command opens before it serves. close releases it in the
// reverse order of opening; each failure is logged, because the command is stopping either way.
type natscalloutApp struct {
	logger      *slog.Logger
	vault       *config.ManagedVaultClient
	provider    config.SecretProvider
	telemetry   *telemetry.Provider
	pool        *pgxpool.Pool
	issuer      nkeys.KeyPair
	xkey        nkeys.KeyPair
	conn        *nats.Conn
	lockouts    func()
	unsubscribe func() error
	cfg         config.NATSAuthCallout
}

func runNatscallout(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(natscalloutService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	printKeys := fs.Bool("print-keys", false, "print callout key material, generating new seeds or deriving the public keys from ISSUER_SEED and XKEY_SEED, then exit")
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, natscalloutService)
	}
	if *printKeys {
		if err := natskeys.WriteKeys(env.Stdout); err != nil {
			return fmt.Errorf("print keys: %w", err)
		}
		return nil
	}

	app, err := openNatscallout(ctx, env)
	if err != nil {
		return err
	}
	defer app.close(ctx)
	return app.serve(ctx)
}

// openNatscallout resolves configuration and connects each dependency, in the order mxRaven's
// cmd/nats-auth-callout opened them. A failure closes what was already opened.
func openNatscallout(ctx context.Context, env Env) (*natscalloutApp, error) {
	boot, err := config.LoadBootstrap()
	if err != nil {
		return nil, fmt.Errorf("load bootstrap config: %w", err)
	}
	logger, err := telemetry.ConfigureDefaultLogger(env.Stdout, natscalloutService, boot.Env, boot.LogLevel)
	if err != nil {
		return nil, fmt.Errorf("configure logger: %w", err)
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	vault, err := config.NewManagedVaultClient(ctx, boot)
	if err != nil {
		return nil, fmt.Errorf("open vault client: %w", err)
	}
	provider, err := config.NewRuntimeSecretProviderWithVaultClient(ctx, boot, vault.Client())
	if err != nil {
		_ = vault.Close()
		return nil, fmt.Errorf("open secret provider: %w", err)
	}
	app := &natscalloutApp{logger: logger, vault: vault, provider: provider}
	if err := app.connect(ctx, cfg, boot); err != nil {
		app.close(ctx)
		return nil, err
	}
	return app, nil
}

// connect resolves the secrets, then opens telemetry, Postgres, and the client tier connection the
// callout answers on.
func (a *natscalloutApp) connect(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	if err := a.resolveSecrets(ctx, cfg); err != nil {
		return err
	}
	var err error
	if a.telemetry, err = telemetry.Init(ctx, natscalloutService, boot.Env, ledgerWriterOTLPEndpoint); err != nil {
		return fmt.Errorf("init telemetry: %w", err)
	}
	if a.pool, err = postgres.New(ctx, cfg.DB); err != nil {
		return fmt.Errorf("open postgres pool: %w", err)
	}
	if err := verifyNatscalloutSchema(ctx, a.pool); err != nil {
		return err
	}
	// The callout talks to the client-facing tier, not the internal cluster: the tier is the server
	// whose connections it authorizes. That hop is in-cluster and plaintext because the tier
	// terminates public TLS at the ingress, so the shared nats.tls_* settings, which name the
	// internal cluster, must not be inherited here. The URL comes from this service's own nats
	// secret, which points at the client tier.
	a.conn, err = bus.ConnectCore(bus.ConnectionConfig{
		URL:         cfg.NATS.URL,
		InboxPrefix: cfg.NATS.InboxPrefix,
		Username:    cfg.NATS.Username,
		Password:    cfg.NATS.Password,
	})
	if err != nil {
		return fmt.Errorf("connect to the client-facing nats tier: %w", err)
	}
	return a.start(ctx)
}

// resolveSecrets fills in the credentials every dependency authenticates with, and the callout's
// own signing and sealing seeds.
func (a *natscalloutApp) resolveSecrets(ctx context.Context, cfg *config.App) error {
	var err error
	cfg.DB, err = config.ResolveDatabaseSecrets(ctx, a.provider, natscalloutService, cfg.DB)
	if err != nil {
		return fmt.Errorf("resolve database secrets: %w", err)
	}
	cfg.NATS, err = config.ResolveNATSSecrets(ctx, a.provider, natscalloutService, cfg.NATS)
	if err != nil {
		return fmt.Errorf("resolve nats secrets: %w", err)
	}
	if a.cfg, err = config.ResolveNATSAuthCallout(cfg.NATSAuthCallout); err != nil {
		return fmt.Errorf("resolve nats auth callout: %w", err)
	}
	if a.cfg, err = config.ResolveNATSAuthCalloutSecrets(ctx, a.provider, natscalloutService, a.cfg); err != nil {
		return fmt.Errorf("resolve nats auth callout secrets: %w", err)
	}
	return nil
}

// verifyNatscalloutSchema checks the schema version this binary needs instead of migrating it: only
// corbie migrate writes the schema.
func verifyNatscalloutSchema(ctx context.Context, pool *pgxpool.Pool) error {
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()
	if err := pgmigrations.Verify(ctx, db); err != nil {
		return fmt.Errorf("postgres schema is not ready: %w", err)
	}
	return nil
}

// start builds the verifier and handler from the resolved seeds, then subscribes to the
// authorization subject so the tier's requests reach them.
func (a *natscalloutApp) start(ctx context.Context) error {
	handler, err := a.newHandler(ctx)
	if err != nil {
		return err
	}
	sub, err := a.conn.Subscribe(authCalloutSubject, func(msg *nats.Msg) {
		respond(ctx, a.logger, handler, a.conn, msg)
	})
	if err != nil {
		return fmt.Errorf("subscribe to %s: %w", authCalloutSubject, err)
	}
	a.unsubscribe = sub.Unsubscribe
	if err := a.conn.Flush(); err != nil {
		return fmt.Errorf("flush the authorization handler: %w", err)
	}
	return nil
}

// newHandler builds the failure budget, the verifier, and the callout handler.
func (a *natscalloutApp) newHandler(ctx context.Context) (*natscallout.Handler, error) {
	var err error
	if a.issuer, err = nkeys.FromSeed([]byte(a.cfg.IssuerSeed)); err != nil {
		return nil, fmt.Errorf("invalid issuer account seed: %w", err)
	}
	if a.xkey, err = nkeys.FromCurveSeed([]byte(a.cfg.XKeySeed)); err != nil {
		return nil, fmt.Errorf("invalid xkey seed: %w", err)
	}
	store, err := natscallout.NewDBStore(db.New(a.pool))
	if err != nil {
		return nil, fmt.Errorf("create api key store: %w", err)
	}
	lockouts, closeLockouts, err := newNatscalloutLockouts(ctx, a.cfg)
	if err != nil {
		return nil, fmt.Errorf("create failure budget: %w", err)
	}
	a.lockouts = closeLockouts
	verifier, err := natscallout.NewVerifier(store, lockouts, natscallout.VerifierConfig{
		CacheTTL:     time.Duration(a.cfg.CacheTTLSeconds) * time.Second,
		CacheEntries: a.cfg.CacheEntries,
	})
	if err != nil {
		return nil, fmt.Errorf("create verifier: %w", err)
	}
	handler, err := natscallout.NewHandler(verifier, a.issuer, a.xkey, natscallout.HandlerConfig{
		Account:     a.cfg.Account,
		JWTLifetime: time.Duration(a.cfg.JWTLifetimeSeconds) * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("create callout handler: %w", err)
	}
	return handler, nil
}

// newNatscalloutLockouts returns the failure budget for client authentication. Valkey is the
// production backend because the budget has to be shared across callout replicas; the in-memory
// budget exists for development and is shared with nothing.
func newNatscalloutLockouts(ctx context.Context, cfg config.NATSAuthCallout) (natscallout.Lockouts, func(), error) {
	policy := natscallout.LockoutPolicy{
		LockoutDuration: time.Duration(cfg.FailedAuth.LockoutSeconds) * time.Second,
		RatePerMinute:   cfg.FailedAuth.RatePerMinute,
		Burst:           cfg.FailedAuth.Burst,
	}
	if len(cfg.Valkey.Addresses) == 0 {
		budget, err := natscallout.NewMemoryLockouts(policy)
		if err != nil {
			return nil, nil, err
		}
		return budget, func() {}, nil
	}
	budget, err := natscallout.NewValkeyLockouts(ctx, natscallout.ValkeyOptions{
		Addresses:       cfg.Valkey.Addresses,
		Username:        cfg.Valkey.Username,
		Password:        cfg.Valkey.Password,
		DB:              cfg.Valkey.DB,
		KeyPrefix:       cfg.Valkey.KeyPrefix,
		HashTag:         cfg.Valkey.HashTag,
		TLSCAFile:       cfg.Valkey.TLSCAFile,
		TLSServerName:   cfg.Valkey.TLSServerName,
		ConnectTimeout:  time.Duration(cfg.Valkey.ConnectTimeoutSeconds) * time.Second,
		ForceSingleNode: len(cfg.Valkey.Addresses) == 1,
	}, policy)
	if err != nil {
		return nil, nil, err
	}
	return budget, budget.Close, nil
}

// respond handles one authorization request. A credential refusal is answered with a signed error
// response; an infrastructure failure publishes nothing and lets the server reject the connection
// when the callout times out.
func respond(ctx context.Context, logger *slog.Logger, handler *natscallout.Handler, conn *nats.Conn, msg *nats.Msg) {
	serverXKey := ""
	if msg.Header != nil {
		serverXKey = msg.Header.Get(serverXKeyHeader)
	}
	response, err := handler.Handle(ctx, msg.Data, serverXKey)
	if err != nil {
		logger.Warn("authorization request failed", "err", err)
		return
	}
	if msg.Reply == "" {
		logger.Warn("authorization request has no reply subject")
		return
	}
	if err := conn.Publish(msg.Reply, response); err != nil {
		logger.Error("failed to publish the authorization response", "err", err)
	}
}

// serve answers authorization requests and serves the probe endpoints until the context ends or
// the probe server fails.
func (a *natscalloutApp) serve(ctx context.Context) error {
	ready := &probes.ReadyFlag{}
	probeServer, err := probes.StartServer(a.cfg.Probes.Addr, probes.Options{
		Logger: a.logger,
		Ready:  ready.IsReady,
		Checks: []probes.Check{
			probes.Database(a.pool.Ping),
			probes.NATS(a.conn),
		},
	})
	if err != nil {
		return fmt.Errorf("start probe server: %w", err)
	}
	defer a.stopProbes(ctx, ready, probeServer)

	ready.SetReady(true)
	a.logger.Info("starting",
		"service", natscalloutService,
		"account", a.cfg.Account,
		"jwt_lifetime_seconds", a.cfg.JWTLifetimeSeconds,
		"cache_ttl_seconds", a.cfg.CacheTTLSeconds,
	)
	select {
	case <-ctx.Done():
	case err := <-probeServer.Errors():
		if err != nil {
			return fmt.Errorf("probe server stopped: %w", err)
		}
	}
	a.logger.Info("shutting down", "service", natscalloutService)
	return nil
}

// stopProbes closes the readiness gate and shuts the probe server down.
func (a *natscalloutApp) stopProbes(ctx context.Context, ready *probes.ReadyFlag, server *probes.Server) {
	ready.SetReady(false)
	shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ledgerWriterShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutCtx); err != nil {
		a.logger.Error("failed to stop probe server", "err", err)
	}
}

// close releases what connect opened, newest first.
func (a *natscalloutApp) close(ctx context.Context) {
	if a == nil {
		return
	}
	if a.unsubscribe != nil {
		if err := a.unsubscribe(); err != nil {
			a.logger.Error("failed to unsubscribe from the authorization subject", "err", err)
		}
	}
	if a.conn != nil {
		a.conn.Close()
	}
	if a.lockouts != nil {
		a.lockouts()
	}
	if a.issuer != nil {
		a.issuer.Wipe()
	}
	if a.xkey != nil {
		a.xkey.Wipe()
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
	if a.vault != nil {
		if err := a.vault.Close(); err != nil {
			a.logger.Error("failed to close vault client", "err", err)
		}
	}
}
