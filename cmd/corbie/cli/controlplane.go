package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/relaycreds"
	"corbie.sh/controlplane/server"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/delivery/smtp"
	"corbie.sh/secrets"
	"corbie.sh/store/postgres"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

// controlPlaneService names the command when it reads its secrets.
const controlPlaneService = "controlplane"

// controlPlaneReadHeaderTimeout bounds how long a client may take to send a request's headers.
const controlPlaneReadHeaderTimeout = 10 * time.Second

func controlPlaneCommand() Command {
	return Command{
		Name:    controlPlaneService,
		Summary: "serve the control-plane API and answer edge agents' relay credential requests",
		Run:     runControlPlane,
	}
}

// controlPlaneApp is everything the command opens before it serves. close releases it in the
// reverse order of opening.
type controlPlaneApp struct {
	logger    *slog.Logger
	vault     *config.ManagedVaultClient
	provider  config.SecretProvider
	telemetry *telemetry.Provider
	pool      *pgxpool.Pool
	bus       *bus.Client
	http      *http.Server
	broker    *relaycreds.Broker
}

func runControlPlane(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(controlPlaneService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, controlPlaneService)
	}
	boot, err := config.LoadBootstrap()
	if err != nil {
		return fmt.Errorf("load bootstrap config: %w", err)
	}
	logger, err := telemetry.ConfigureDefaultLogger(env.Stdout, controlPlaneService, boot.Env, boot.LogLevel)
	if err != nil {
		return fmt.Errorf("configure logger: %w", err)
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	app := &controlPlaneApp{logger: logger}
	defer app.close(ctx)
	if err := app.connect(ctx, cfg, boot); err != nil {
		return err
	}
	return app.serve(ctx)
}

// connect resolves the secrets, then opens telemetry, Postgres, the bus, the API, and the relay
// credential broker.
func (a *controlPlaneApp) connect(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	var err error
	if a.vault, err = config.NewManagedVaultClient(ctx, boot); err != nil {
		return fmt.Errorf("open vault client: %w", err)
	}
	if a.provider, err = config.NewRuntimeSecretProviderWithVaultClient(ctx, boot, a.vault.Client()); err != nil {
		return fmt.Errorf("open secret provider: %w", err)
	}
	if err := resolveControlPlaneSecrets(ctx, a.provider, cfg); err != nil {
		return err
	}
	controlPlane, err := config.ResolveControlPlane(cfg.Env, cfg.ControlPlane)
	if err != nil {
		return fmt.Errorf("resolve control plane: %w", err)
	}
	if a.telemetry, err = telemetry.Init(ctx, controlPlaneService, boot.Env, serviceOTLPEndpoint); err != nil {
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
	if err := a.openAPI(ctx, controlPlane.Addr); err != nil {
		return err
	}
	return a.openBroker(boot, cfg.Accept.RelayGrants)
}

// resolveControlPlaneSecrets fills in the credentials every dependency authenticates with and the
// key ring relay grants are verified with.
func resolveControlPlaneSecrets(ctx context.Context, provider config.SecretProvider, cfg *config.App) error {
	var err error
	if cfg.DB, err = config.ResolveDatabaseSecrets(ctx, provider, controlPlaneService, cfg.DB); err != nil {
		return fmt.Errorf("resolve database secrets: %w", err)
	}
	if cfg.NATS, err = config.ResolveNATSSecrets(ctx, provider, controlPlaneService, cfg.NATS); err != nil {
		return fmt.Errorf("resolve nats secrets: %w", err)
	}
	if cfg.ControlPlane, err = config.ResolveControlPlaneSecrets(ctx, provider, controlPlaneService, cfg.ControlPlane); err != nil {
		return fmt.Errorf("resolve control plane secrets: %w", err)
	}
	if cfg.Accept.RelayGrants, err = config.ResolveHMACKeyRingSecrets(ctx, provider, controlPlaneService, "accept.relay_grants", cfg.Accept.RelayGrants); err != nil {
		return fmt.Errorf("resolve relay grant secrets: %w", err)
	}
	return nil
}

// openAPI builds the resources, the control-plane handler, and its HTTP server.
func (a *controlPlaneApp) openAPI(ctx context.Context, addr string) error {
	tenants, err := a.openTenants(ctx)
	if err != nil {
		return err
	}
	handler, err := server.New(server.Options{
		Logger:  a.logger,
		Holds:   db.New(a.pool),
		Tenants: tenants,
		Readiness: []probes.Check{
			probes.Database(a.pool.Ping),
			probes.NATS(a.bus),
			probes.VaultToken(a.vault.Client()),
		},
	})
	if err != nil {
		return fmt.Errorf("build control-plane API: %w", err)
	}
	a.http = &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: controlPlaneReadHeaderTimeout}
	return nil
}

// openTenants builds the workspace resource. The hold bucket must exist: bootstrap creates it.
func (a *controlPlaneApp) openTenants(ctx context.Context) (*tenant.Service, error) {
	bucket, err := a.bus.JetStream().KeyValue(ctx, bus.EdgeHoldsBucket)
	if err != nil {
		return nil, fmt.Errorf("open the %s bucket: %w", bus.EdgeHoldsBucket, err)
	}
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	tenants, err := tenant.NewService(tenant.Options{Store: db.New(a.pool), Tx: tx, Bucket: bucket, Logger: a.logger})
	if err != nil {
		return nil, fmt.Errorf("build workspace resource: %w", err)
	}
	return tenants, nil
}

// openBroker builds the broker that answers edge agents' relay credential requests, verifying each
// request's grant with the accept path's key ring.
func (a *controlPlaneApp) openBroker(boot *config.Bootstrap, ring config.HMACKeyRing) error {
	grants, err := newRelayGrantSigner(ring)
	if err != nil {
		return err
	}
	relaySecrets, err := secrets.NewVaultTenantResourceSecretStore(a.vault.Client(), boot.Vault.MountPath)
	if err != nil {
		return fmt.Errorf("open relay secret store: %w", err)
	}
	queries := db.New(a.pool)
	a.broker, err = relaycreds.New(relaycreds.Options{
		Grants:     grants,
		Store:      queries,
		Smarthosts: smtp.StoredSmarthosts{Queries: queries, Secrets: relaySecrets},
		Logger:     a.logger,
	})
	if err != nil {
		return fmt.Errorf("build relay credential broker: %w", err)
	}
	return nil
}

// serve runs the API and the broker until the context ends or either fails, then stops both.
func (a *controlPlaneApp) serve(ctx context.Context) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", a.http.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", a.http.Addr, err)
	}
	a.logger.Info("starting", "service", controlPlaneService, "addr", listener.Addr().String())
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error {
		if err := a.http.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve control-plane API: %w", err)
		}
		return nil
	})
	group.Go(func() error { return a.broker.Serve(ctx, a.bus.JetStream().Conn()) })
	group.Go(func() error {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serviceShutdownTimeout)
		defer cancel()
		return a.http.Shutdown(shutCtx)
	})
	err = group.Wait()
	a.logger.Info("shutting down", "service", controlPlaneService)
	return err
}

// close releases what connect opened, newest first.
func (a *controlPlaneApp) close(ctx context.Context) {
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
	if a.vault != nil {
		if err := a.vault.Close(); err != nil {
			a.logger.Error("failed to close vault client", "err", err)
		}
	}
}
