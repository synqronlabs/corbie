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

	"github.com/nats-io/nats.go/jetstream"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/dns"
	"corbie.sh/dns/etcd"
	"corbie.sh/secrets"
	"corbie.sh/service/scheduler"
	"corbie.sh/store/postgres"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/systemmail"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

// schedulerService names the command when it reads its secrets.
const schedulerService = "scheduler"

func schedulerCommand(registerSystemMail func(*systemmail.Catalog) error) Command {
	return Command{
		Name:    schedulerService,
		Summary: "run durable reconciliation jobs: DNS provisioning and verification",
		Run: func(ctx context.Context, env Env, args []string) error {
			return runScheduler(ctx, env, args, registerSystemMail)
		},
	}
}

// schedulerApp is everything the command opens before it serves. close releases it in the reverse
// order of opening; each failure is logged, because the command is stopping either way.
type schedulerApp struct {
	logger             *slog.Logger
	vault              *config.ManagedVaultClient
	provider           config.SecretProvider
	telemetry          *telemetry.Provider
	pool               *pgxpool.Pool
	etcd               *etcd.Client
	dns                *dns.Store
	bus                *bus.Client
	holds              jetstream.KeyValue
	service            *scheduler.Service
	registerSystemMail func(*systemmail.Catalog) error
}

func runScheduler(ctx context.Context, env Env, args []string, registerSystemMail func(*systemmail.Catalog) error) error {
	fs := flag.NewFlagSet(schedulerService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, schedulerService)
	}
	boot, err := config.LoadBootstrap()
	if err != nil {
		return fmt.Errorf("load bootstrap config: %w", err)
	}
	logger, err := telemetry.ConfigureDefaultLogger(env.Stdout, schedulerService, boot.Env, boot.LogLevel)
	if err != nil {
		return fmt.Errorf("configure logger: %w", err)
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	app := &schedulerApp{logger: logger, registerSystemMail: registerSystemMail}
	defer app.close(ctx)
	if err := app.connect(ctx, cfg, boot); err != nil {
		return err
	}
	return app.serve(ctx)
}

// connect opens Vault and the secret provider, resolves the secrets, then opens telemetry,
// Postgres, etcd, the DNS projection, the bus, and the service, in Corbie's order.
func (a *schedulerApp) connect(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	var err error
	if a.vault, err = config.NewManagedVaultClient(ctx, boot); err != nil {
		return fmt.Errorf("open vault client: %w", err)
	}
	if a.provider, err = config.NewRuntimeSecretProviderWithVaultClient(ctx, boot, a.vault.Client()); err != nil {
		return fmt.Errorf("open secret provider: %w", err)
	}
	if err := resolveSchedulerSecrets(ctx, a.provider, cfg); err != nil {
		return err
	}
	controlPlane, err := config.ResolveControlPlane(cfg.Env, cfg.ControlPlane)
	if err != nil {
		return fmt.Errorf("resolve control plane: %w", err)
	}
	schedulerCfg := config.ResolveScheduler(cfg.Scheduler)
	etcdCfg, err := config.ResolveEtcd(cfg.Etcd)
	if err != nil {
		return fmt.Errorf("resolve etcd: %w", err)
	}
	if a.telemetry, err = telemetry.Init(ctx, schedulerService, boot.Env, serviceOTLPEndpoint, telemetry.WithServiceVersion(Version())); err != nil {
		return fmt.Errorf("init telemetry: %w", err)
	}
	if a.pool, err = postgres.New(ctx, cfg.DB); err != nil {
		return fmt.Errorf("open postgres pool: %w", err)
	}
	if err := verifyPostgresSchema(ctx, a.pool); err != nil {
		return err
	}
	if a.etcd, err = openEtcd(etcdCfg); err != nil {
		return err
	}
	if a.dns, err = openSchedulerDNS(ctx, a.etcd, etcdCfg, controlPlane, a.logger); err != nil {
		return err
	}
	if a.bus, err = bus.Connect(cfg.NATS.ConnectionConfig(cfg.Env)); err != nil {
		return fmt.Errorf("connect to nats: %w", err)
	}
	if a.holds, err = a.bus.JetStream().KeyValue(ctx, bus.EdgeHoldsBucket); err != nil {
		return fmt.Errorf("open the %s bucket: %w", bus.EdgeHoldsBucket, err)
	}
	return a.openService(boot, controlPlane, schedulerCfg)
}

// resolveSchedulerSecrets fills in the credentials every dependency authenticates with.
func resolveSchedulerSecrets(ctx context.Context, provider config.SecretProvider, cfg *config.App) error {
	var err error
	if cfg.DB, err = config.ResolveDatabaseSecrets(ctx, provider, schedulerService, cfg.DB); err != nil {
		return fmt.Errorf("resolve database secrets: %w", err)
	}
	if cfg.NATS, err = config.ResolveNATSSecrets(ctx, provider, schedulerService, cfg.NATS); err != nil {
		return fmt.Errorf("resolve nats secrets: %w", err)
	}
	if cfg.Etcd, err = config.ResolveEtcdSecrets(ctx, provider, schedulerService, cfg.Etcd); err != nil {
		return fmt.Errorf("resolve etcd secrets: %w", err)
	}
	if cfg.ControlPlane, err = config.ResolveControlPlaneSecrets(ctx, provider, schedulerService, cfg.ControlPlane); err != nil {
		return fmt.Errorf("resolve control plane secrets: %w", err)
	}
	return nil
}

// openEtcd connects the etcd client the DNS projection writes through.
func openEtcd(cfg config.Etcd) (*etcd.Client, error) {
	client, err := etcd.New(etcd.Config{
		Endpoints:   cfg.Endpoints,
		Username:    cfg.Username,
		Password:    cfg.Password,
		DialTimeout: time.Duration(cfg.DialTimeoutSeconds) * time.Second,
		// The production user is scoped to /skydns/, so readiness proves authorization with a range
		// read rather than the root-only Status RPC.
		HealthPrefix: cfg.DNSPathPrefix,
		TLS: etcd.TLSConfig{
			CAFile:   cfg.TLSCAFile,
			CertFile: cfg.TLSCertFile,
			KeyFile:  cfg.TLSKeyFile,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("open etcd client: %w", err)
	}
	return client, nil
}

// openSchedulerDNS opens the DNS projection and republishes the configured SPF sending sources, so
// a changed source list converges at startup rather than at the next scan.
func openSchedulerDNS(ctx context.Context, client *etcd.Client, etcdCfg config.Etcd, controlPlane config.ControlPlane, logger *slog.Logger) (*dns.Store, error) {
	projection, err := openDNSProjection(client, etcdCfg, controlPlane)
	if err != nil {
		return nil, err
	}
	if err := projection.ReconcileAuthorizedSendingSources(ctx, controlPlane.DNS.AuthorizedSendingSources); err != nil {
		return nil, fmt.Errorf("reconcile authorized SPF sending sources: %w", err)
	}
	logger.Info("dns projection ready", "zone", controlPlane.DNS.PlatformZone)
	return projection, nil
}

// openService builds the scheduler service with the readiness checks it serves itself.
func (a *schedulerApp) openService(boot *config.Bootstrap, controlPlane config.ControlPlane, schedulerCfg config.Scheduler) error {
	domainKeys, err := secrets.NewVaultDomainKeyStore(a.vault.Client(), boot.Vault.MountPath)
	if err != nil {
		return fmt.Errorf("open domain key store: %w", err)
	}
	resourceSecrets, err := secrets.NewVaultTenantResourceSecretStore(a.vault.Client(), boot.Vault.MountPath)
	if err != nil {
		return fmt.Errorf("open resource secret store: %w", err)
	}
	settings := scheduler.PlatformMailSettings{
		Enabled:             controlPlane.PlatformMail.Enabled,
		FromAddress:         controlPlane.PlatformMail.FromAddress,
		ReplyToAddress:      controlPlane.PlatformMail.ReplyToAddress,
		SupportAddress:      controlPlane.PlatformMail.SupportAddress,
		SiteBaseURL:         controlPlane.PlatformMail.SiteBaseURL,
		DashboardBaseURL:    controlPlane.PlatformMail.DashboardBaseURL,
		ConfirmationBaseURL: controlPlane.PlatformMail.ConfirmationBaseURL,
	}
	if settings.Enabled {
		// The scheduler owns the queue, so it owns the submission connection too.
		transport, err := systemmail.NewSMTPTransport(systemmail.SMTPConfig{
			Host:                  controlPlane.PlatformMail.SMTP.Host,
			Port:                  controlPlane.PlatformMail.SMTP.Port,
			TLSMode:               controlPlane.PlatformMail.SMTP.TLSMode,
			EHLOHostname:          controlPlane.PlatformMail.SMTP.EHLOHostname,
			FromAddress:           controlPlane.PlatformMail.FromAddress,
			ReplyToAddress:        controlPlane.PlatformMail.ReplyToAddress,
			Username:              controlPlane.PlatformMail.SMTP.Username,
			Password:              controlPlane.PlatformMail.SMTP.Password,
			ConnectTimeoutSeconds: controlPlane.PlatformMail.SMTP.ConnectTimeoutSeconds,
			ReadTimeoutSeconds:    controlPlane.PlatformMail.SMTP.ReadTimeoutSeconds,
			WriteTimeoutSeconds:   controlPlane.PlatformMail.SMTP.WriteTimeoutSeconds,
		})
		if err != nil {
			return fmt.Errorf("build system mail transport: %w", err)
		}
		settings.Transport = transport
	}
	catalog := systemmail.NewCatalog()
	if a.registerSystemMail != nil {
		if err := a.registerSystemMail(catalog); err != nil {
			return fmt.Errorf("register system mail templates: %w", err)
		}
	}
	a.service = scheduler.New(a.logger, scheduler.Options{
		Queries:              db.New(a.pool),
		TxRunner:             scheduler.NewQueryTxRunner(a.pool),
		Catalog:              catalog,
		MessagingClient:      a.bus,
		Holds:                a.holds,
		SecretCleanup:        resourceSecrets,
		IntegrationSecrets:   resourceSecrets,
		PlatformMail:         settings,
		DomainKeys:           domainKeys,
		DomainDNSStore:       a.dns,
		DNS:                  controlPlane.DNS,
		ProbeAddr:            schedulerCfg.Probes.Addr,
		ReadinessChecks:      a.readinessChecks(controlPlane),
		JobLeaseTimeout:      time.Duration(schedulerCfg.Workflow.LeaseTimeoutSeconds) * time.Second,
		DKIMRotationInterval: time.Duration(schedulerCfg.DKIMRotation.IntervalDays) * 24 * time.Hour,
	})
	return nil
}

// readinessChecks names the dependencies the scheduler reports in its own /readyz.
func (a *schedulerApp) readinessChecks(controlPlane config.ControlPlane) []probes.Check {
	return []probes.Check{
		probes.Database(a.pool.Ping),
		probes.NATS(a.bus),
		probes.Named("etcd", a.etcd.Health),
		probes.DNSNS("dns", controlPlane.DNS.PlatformZone),
		probes.VaultToken(a.vault.Client()),
	}
}

// serve runs the drivers, the scans, and the job worker until the context ends.
func (a *schedulerApp) serve(ctx context.Context) error {
	a.logger.Info("starting", "service", schedulerService)
	if err := a.service.Run(ctx); err != nil {
		return fmt.Errorf("scheduler exited with error: %w", err)
	}
	a.logger.Info("shutting down", "service", schedulerService)
	return nil
}

// close releases what connect opened, newest first.
func (a *schedulerApp) close(ctx context.Context) {
	if a == nil {
		return
	}
	if a.bus != nil {
		a.bus.Close()
	}
	if a.etcd != nil {
		if err := a.etcd.Close(); err != nil {
			a.logger.Error("failed to close etcd client", "err", err)
		}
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

// openDNSProjection opens the platform's DNS records in etcd, in the configured zone.
func openDNSProjection(client *etcd.Client, etcdCfg config.Etcd, controlPlane config.ControlPlane) (*dns.Store, error) {
	projection, err := dns.New(client, dns.Config{
		PathPrefix: etcdCfg.DNSPathPrefix,
		Zone:       controlPlane.DNS.PlatformZone,
		DefaultTTL: recordTTL(controlPlane),
	})
	if err != nil {
		return nil, fmt.Errorf("open DNS projection: %w", err)
	}
	return projection, nil
}

// recordTTL is the configured TTL of the platform's records, or the default.
func recordTTL(controlPlane config.ControlPlane) uint32 {
	if controlPlane.DNS.RecordTTLSeconds <= 0 {
		return dns.DefaultTTL
	}
	return uint32(controlPlane.DNS.RecordTTLSeconds) // #nosec G115 -- TTL is validated configuration
}
