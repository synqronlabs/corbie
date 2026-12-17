// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valkey-io/valkey-go"
	"golang.org/x/sync/errgroup"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/controlplane/analytics"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/audit"
	"corbie.sh/controlplane/autoreply"
	"corbie.sh/controlplane/credential"
	"corbie.sh/controlplane/deliverability"
	"corbie.sh/controlplane/domain"
	"corbie.sh/controlplane/forwarding"
	"corbie.sh/controlplane/inboundroute"
	"corbie.sh/controlplane/ippool"
	"corbie.sh/controlplane/listener"
	"corbie.sh/controlplane/quota"
	"corbie.sh/controlplane/ratelimit"
	"corbie.sh/controlplane/recipientset"
	"corbie.sh/controlplane/relay"
	"corbie.sh/controlplane/relaycreds"
	"corbie.sh/controlplane/routingscript"
	"corbie.sh/controlplane/server"
	"corbie.sh/controlplane/storage"
	"corbie.sh/controlplane/suppression"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/controlplane/webhook"
	"corbie.sh/controlplane/webhooksub"
	"corbie.sh/delivery/smtp"
	"corbie.sh/dns"
	"corbie.sh/dns/etcd"
	rootlimit "corbie.sh/ratelimit"
	"corbie.sh/routing/luabox"
	"corbie.sh/secrets"
	"corbie.sh/store/postgres"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

// controlPlaneService names the command when it reads its secrets.
const controlPlaneService = config.ControlPlaneServiceName

// controlPlaneReadHeaderTimeout bounds how long a client may take to send a request's headers.
const controlPlaneReadHeaderTimeout = 10 * time.Second

// The journal's sweeps: a new pool's stream should exist before its first task, while agent
// configuration and suppression drift tolerate a longer interval.
const (
	poolConvergeInterval        = 15 * time.Second
	agentConvergeInterval       = time.Minute
	suppressionConvergeInterval = 5 * time.Minute
)

func controlPlaneCommand(ext ControlPlaneExtension) Command {
	return Command{
		Name:    controlPlaneService,
		Summary: "serve the control-plane API and answer edge agents' relay credential requests",
		Run: func(ctx context.Context, env Env, args []string) error {
			return runControlPlane(ctx, env, args, ext)
		},
	}
}

// controlPlaneApp is everything the command opens before it serves. close releases it in the
// reverse order of opening.
type controlPlaneApp struct {
	logger        *slog.Logger
	extension     ControlPlaneExtension
	contributions ControlPlaneContributions
	vault         *config.ManagedVaultClient
	provider      config.SecretProvider
	telemetry     *telemetry.Provider
	pool          *pgxpool.Pool
	etcd          *etcd.Client
	valkey        valkey.Client
	bus           *bus.Client
	tier          *bus.Client
	listeners     *listener.Service
	subscriptions *webhooksub.Service
	http          *http.Server
	broker        *relaycreds.Broker
	mailAnalytics *analytics.Store
	engine        *luabox.Engine
	journal       *ippool.Journal
	agents        *ippool.AgentService
	limiter       *rootlimit.ValkeyLimiter
}

func runControlPlane(ctx context.Context, env Env, args []string, ext ControlPlaneExtension) error {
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
	app := &controlPlaneApp{logger: logger, extension: ext}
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
	etcdCfg, err := config.ResolveEtcd(cfg.Etcd)
	if err != nil {
		return fmt.Errorf("resolve etcd: %w", err)
	}
	if a.telemetry, err = telemetry.Init(ctx, controlPlaneService, boot.Env, serviceOTLPEndpoint, telemetry.WithServiceVersion(Version())); err != nil {
		return fmt.Errorf("init telemetry: %w", err)
	}
	if a.pool, err = postgres.New(ctx, cfg.DB); err != nil {
		return fmt.Errorf("open postgres pool: %w", err)
	}
	if err := a.openAnalytics(ctx, cfg); err != nil {
		return err
	}
	if err := verifyPostgresSchema(ctx, a.pool); err != nil {
		return err
	}
	if a.etcd, err = openEtcd(etcdCfg); err != nil {
		return err
	}
	if a.bus, err = bus.Connect(cfg.NATS.ConnectionConfig(cfg.Env)); err != nil {
		return fmt.Errorf("connect to nats: %w", err)
	}
	if err := a.openClientTier(ctx, cfg); err != nil {
		return err
	}
	if err := a.extend(ctx, cfg); err != nil {
		return err
	}
	if err := a.openAPI(ctx, boot, etcdCfg, controlPlane, cfg.Env, cfg.ScriptHTTP.AllowPrivateDestinations); err != nil {
		return err
	}
	return a.openBroker(boot, cfg.Accept.RelayGrants)
}

// openAnalytics opens the ClickHouse analytics store and verifies its schema.
func (a *controlPlaneApp) openAnalytics(ctx context.Context, cfg *config.App) error {
	var err error
	if a.mailAnalytics, err = analytics.NewStore(cfg.ClickHouse.DSN, cfg.ClickHouse); err != nil {
		return fmt.Errorf("open mail analytics store: %w", err)
	}
	if err := a.mailAnalytics.Ping(ctx); err != nil {
		return fmt.Errorf("ping mail analytics clickhouse: %w", err)
	}
	if err := a.mailAnalytics.VerifySchema(ctx); err != nil {
		return fmt.Errorf("verify mail analytics schema: %w", err)
	}
	return nil
}

// extend asks the cloud extension what to add to the server, after the dependencies it may use are
// open.
func (a *controlPlaneApp) extend(ctx context.Context, cfg *config.App) error {
	contributions, err := controlPlaneContributions(ctx, a.extension, ControlPlaneDeps{
		Pool: a.pool, Logger: a.logger, Config: cfg, Secrets: a.provider, Bus: a.bus,
	})
	if err != nil {
		return err
	}
	a.contributions = contributions
	return nil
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
	if cfg.Etcd, err = config.ResolveEtcdSecrets(ctx, provider, controlPlaneService, cfg.Etcd); err != nil {
		return fmt.Errorf("resolve etcd secrets: %w", err)
	}
	if cfg.ControlPlane, err = config.ResolveControlPlaneSecrets(ctx, provider, controlPlaneService, cfg.ControlPlane); err != nil {
		return fmt.Errorf("resolve control plane secrets: %w", err)
	}
	if cfg.ControlPlane.Identity, err = config.ResolveControlPlaneIdentity(cfg.Env, cfg.ControlPlane.Identity); err != nil {
		return fmt.Errorf("resolve sign-in configuration: %w", err)
	}
	if cfg.ControlPlane.Identity, err = config.ResolveControlPlaneIdentitySecrets(ctx, provider, controlPlaneService, cfg.ControlPlane.Identity); err != nil {
		return fmt.Errorf("resolve sign-in secrets: %w", err)
	}
	if cfg.ControlPlane.ConnectedApps, err = config.ResolveControlPlaneConnectedApps(ctx, provider, controlPlaneService, cfg.ControlPlane.ConnectedApps); err != nil {
		return fmt.Errorf("resolve connected-app settings: %w", err)
	}
	if cfg.ControlPlane.ClientAddress, err = config.ResolveControlPlaneClientAddress(ctx, provider, controlPlaneService, cfg.ControlPlane.ClientAddress); err != nil {
		return fmt.Errorf("resolve client address settings: %w", err)
	}
	if cfg.Accept.RelayGrants, err = config.ResolveHMACKeyRingSecrets(ctx, provider, controlPlaneService, "accept.relay_grants", cfg.Accept.RelayGrants); err != nil {
		return fmt.Errorf("resolve relay grant secrets: %w", err)
	}
	if cfg.ClickHouse, err = config.ResolveClickHouseSecrets(ctx, provider, controlPlaneService, cfg.ClickHouse); err != nil {
		return fmt.Errorf("resolve clickhouse secrets: %w", err)
	}
	return nil
}

// controlPlaneResources are the resource services the composed API embeds.
type controlPlaneResources struct {
	tenants        *tenant.Service
	domains        *domain.Service
	listeners      *listener.Service
	autoReply      *autoreply.Service
	credentials    *credential.Service
	subscriptions  *webhooksub.Service
	inboundRoutes  *inboundroute.Service
	suppressions   *suppression.Service
	recipientSets  *recipientset.Service
	relays         *relay.Service
	webhooks       *webhook.Service
	storage        *storage.Service
	forwarding     *forwarding.Service
	audit          *audit.Service
	rateLimits     *ratelimit.Service
	quotas         *quota.Service
	routingScripts *routingscript.Service
	ippools        *ippool.Service
	analytics      *analytics.Service
	deliverability *deliverability.Service
	edgeAgents     *ippool.AgentService
}

// openAPI builds the resources, the control-plane handler, and its HTTP server.
func (a *controlPlaneApp) openAPI(ctx context.Context, boot *config.Bootstrap, etcdCfg config.Etcd, controlPlane config.ControlPlane, env string, allowPrivateHTTP bool) error {
	if err := a.openJournal(ctx); err != nil {
		return err
	}
	if err := a.openOperationLimiter(ctx, controlPlane.RateLimits.Valkey); err != nil {
		return err
	}
	resources, err := a.buildResources(ctx, boot, etcdCfg, controlPlane, allowPrivateHTTP)
	if err != nil {
		return err
	}
	opts := server.Options{
		Logger: a.logger, Holds: db.New(a.pool),
		Tenants: resources.tenants, Domains: resources.domains, Listeners: resources.listeners,
		Deliverability: resources.deliverability, AutoReply: resources.autoReply,
		Credentials: resources.credentials, WebhookSubscriptions: resources.subscriptions,
		InboundRoutes: resources.inboundRoutes,
		Suppressions:  resources.suppressions, RecipientSets: resources.recipientSets,
		SMTPRelays: resources.relays, Webhooks: resources.webhooks, Storage: resources.storage,
		Forwarding: resources.forwarding, Audit: resources.audit, RateLimits: resources.rateLimits,
		Quotas: resources.quotas, RoutingScripts: resources.routingScripts,
		IPPools: resources.ippools, EdgeAgents: resources.edgeAgents, Analytics: resources.analytics,
		RateLimiter: a.limiter, ErrorTables: a.contributions.ErrorTables, Mounts: a.contributions.Mounts,
		ClientAddresses: server.ClientAddresses{
			Proxies: controlPlane.ClientAddress.Proxies, DashboardKey: controlPlane.ClientAddress.DashboardKey,
		},
	}
	crypto, err := a.openConnectedApps(controlPlane.ConnectedApps, controlPlane.Identity.PublicURL, env, &opts)
	if err != nil {
		return fmt.Errorf("open connected apps: %w", err)
	}
	if err := a.openIdentity(controlPlane.Identity, controlPlane.PlatformMail, controlPlane.RateLimits.Valkey, &opts, crypto); err != nil {
		return fmt.Errorf("open identity: %w", err)
	}
	opts.Readiness = []probes.Check{
		probes.Database(a.pool.Ping),
		probes.NATS(a.bus),
		probes.VaultToken(a.vault.Client()),
		probes.Named("etcd", a.etcd.Health),
		probes.Named("valkey", a.pingValkey),
		probes.Named("clickhouse_analytics", a.mailAnalytics.Ping),
	}
	opts.Readiness = append(opts.Readiness, a.tierReadiness()...)
	handler, err := server.New(opts)
	if err != nil {
		return fmt.Errorf("build control-plane API: %w", err)
	}
	a.http = &http.Server{Addr: controlPlane.Addr, Handler: handler, ReadHeaderTimeout: controlPlaneReadHeaderTimeout}
	return nil
}

// buildResources constructs every configuration and delivery resource the API embeds.
func (a *controlPlaneApp) buildResources(ctx context.Context, boot *config.Bootstrap, etcdCfg config.Etcd, controlPlane config.ControlPlane, allowPrivateHTTP bool) (controlPlaneResources, error) {
	var resources controlPlaneResources
	if err := a.buildConfigurationResources(ctx, boot, etcdCfg, controlPlane, &resources); err != nil {
		return controlPlaneResources{}, err
	}
	if err := a.buildDeliveryResources(ctx, boot, controlPlane, allowPrivateHTTP, &resources); err != nil {
		return controlPlaneResources{}, err
	}
	return resources, nil
}

// buildConfigurationResources constructs the resources that hold a workspace's mail configuration.
func (a *controlPlaneApp) buildConfigurationResources(ctx context.Context, boot *config.Bootstrap, etcdCfg config.Etcd, controlPlane config.ControlPlane, resources *controlPlaneResources) error {
	var err error
	if resources.tenants, err = a.openTenants(ctx); err != nil {
		return err
	}
	if resources.domains, err = a.openDomains(boot, etcdCfg, controlPlane); err != nil {
		return err
	}
	if resources.listeners, err = a.openListeners(); err != nil {
		return err
	}
	a.listeners = resources.listeners
	if resources.autoReply, err = a.openAutoReply(); err != nil {
		return err
	}
	if resources.credentials, err = a.openCredentials(); err != nil {
		return err
	}
	if resources.subscriptions, err = a.openWebhookSubscriptions(); err != nil {
		return err
	}
	a.subscriptions = resources.subscriptions
	if resources.inboundRoutes, err = a.openInboundRoutes(controlPlane); err != nil {
		return err
	}
	if resources.suppressions, err = a.openSuppressions(); err != nil {
		return err
	}
	if resources.recipientSets, err = a.openRecipientSets(); err != nil {
		return err
	}
	return nil
}

// buildDeliveryResources constructs the resources that route, deliver, record, and limit mail.
func (a *controlPlaneApp) buildDeliveryResources(ctx context.Context, boot *config.Bootstrap, controlPlane config.ControlPlane, allowPrivateHTTP bool, resources *controlPlaneResources) error {
	var err error
	if resources.relays, err = a.openSMTPRelays(boot); err != nil {
		return err
	}
	if resources.webhooks, err = a.openWebhooks(boot, allowPrivateHTTP); err != nil {
		return err
	}
	if resources.storage, err = a.openStorage(boot); err != nil {
		return err
	}
	if resources.forwarding, err = a.openForwarding(controlPlane); err != nil {
		return err
	}
	if resources.audit, err = audit.NewService(audit.Options{Store: db.New(a.pool)}); err != nil {
		return fmt.Errorf("build audit resource: %w", err)
	}
	if resources.rateLimits, err = ratelimit.NewService(ratelimit.Options{Store: db.New(a.pool)}); err != nil {
		return fmt.Errorf("build rate-limit resource: %w", err)
	}
	if resources.quotas, err = a.openQuotas(); err != nil {
		return err
	}
	if resources.routingScripts, err = a.openRoutingScripts(ctx); err != nil {
		return err
	}
	if resources.ippools, err = a.openIPPools(); err != nil {
		return err
	}
	resources.edgeAgents = a.agents
	if resources.analytics, err = analytics.NewService(analytics.Options{
		Analytics: a.mailAnalytics, Listeners: db.New(a.pool), Logger: a.logger,
	}); err != nil {
		return fmt.Errorf("build mail analytics resource: %w", err)
	}
	if resources.deliverability, err = deliverability.NewService(deliverability.Options{
		Store: db.New(a.pool), Logger: a.logger,
	}); err != nil {
		return fmt.Errorf("build deliverability resource: %w", err)
	}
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
	tenants, err := tenant.NewService(tenant.Options{
		Store: db.New(a.pool), Tx: tx, Bucket: bucket, Lifecycle: a.contributions.Lifecycle, Logger: a.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("build workspace resource: %w", err)
	}
	return tenants, nil
}

// openDomains builds the domain resource, which keeps DKIM keys in OpenBao and publishes the
// platform's records through etcd.
func (a *controlPlaneApp) openDomains(boot *config.Bootstrap, etcdCfg config.Etcd, controlPlane config.ControlPlane) (*domain.Service, error) {
	keys, err := secrets.NewVaultDomainKeyStore(a.vault.Client(), boot.Vault.MountPath)
	if err != nil {
		return nil, fmt.Errorf("open domain key store: %w", err)
	}
	projection, err := openDNSProjection(a.etcd, etcdCfg, controlPlane)
	if err != nil {
		return nil, err
	}
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	domains, err := domain.NewService(domain.Options{
		Store: db.New(a.pool), Tx: tx, Keys: keys, DNS: projection, Publisher: a.bus, Logger: a.logger,
		DNSConfig: dns.DomainDNSConfig{
			PlatformZone: controlPlane.DNS.PlatformZone, InboundSMTPHostname: controlPlane.DNS.InboundSMTPHostname,
			RecordTTL: recordTTL(controlPlane),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("build domain resource: %w", err)
	}
	return domains, nil
}

// openOperationLimiter connects the limiter the request middleware enforces operation limits with.
func (a *controlPlaneApp) openOperationLimiter(ctx context.Context, cfg config.ControlPlaneRateLimitValkey) error {
	connectTimeout := time.Duration(cfg.ConnectTimeoutSeconds) * time.Second
	if connectTimeout <= 0 {
		connectTimeout = valkeyConnectTimeout
	}
	limiter, err := rootlimit.NewValkeyLimiter(ctx, rootlimit.ValkeyOptions{
		Addresses: cfg.Addresses, Username: strings.TrimSpace(cfg.Username), Password: cfg.Password,
		DB: cfg.DB, KeyPrefix: cfg.KeyPrefix, ConnectTimeout: connectTimeout,
		ClientName: "corbie-control-plane-rate-limit", TLSCAFile: cfg.TLSCAFile, TLSServerName: cfg.TLSServerName,
	})
	if err != nil {
		return fmt.Errorf("open operation rate limiter: %w", err)
	}
	a.limiter = limiter
	return nil
}

// openJournal builds the projection edge agents read and the agent lifecycle that writes it. The
// buckets are created by NATS bootstrap, so a missing one fails startup rather than a report.
func (a *controlPlaneApp) openJournal(ctx context.Context) error {
	configs, err := a.bus.JetStream().KeyValue(ctx, bus.EdgeAgentsBucket)
	if err != nil {
		return fmt.Errorf("open the %s bucket: %w", bus.EdgeAgentsBucket, err)
	}
	suppressions, err := a.bus.JetStream().KeyValue(ctx, bus.SuppressionBucket)
	if err != nil {
		return fmt.Errorf("open the %s bucket: %w", bus.SuppressionBucket, err)
	}
	queries := db.New(a.pool)
	journal, err := ippool.NewJournal(ippool.JournalOptions{
		Store: queries, Streams: a.bus, Configs: configs, Suppressions: suppressions,
		Logger: a.logger,
	})
	if err != nil {
		return fmt.Errorf("build IP journal: %w", err)
	}
	agents, err := ippool.NewAgentService(ippool.AgentOptions{
		Store: queries, Configs: journal, Logger: a.logger,
	})
	if err != nil {
		return fmt.Errorf("build edge-agent lifecycle: %w", err)
	}
	a.journal, a.agents = journal, agents
	return nil
}

// openIPPools builds the platform IP-pool, address, and lease resource.
func (a *controlPlaneApp) openIPPools() (*ippool.Service, error) {
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	svc, err := ippool.NewService(ippool.Options{Store: db.New(a.pool), Tx: tx})
	if err != nil {
		return nil, fmt.Errorf("build IP-pool resource: %w", err)
	}
	return svc, nil
}

// openRoutingScripts builds the routing-script resource around the one sandbox engine the process
// uses. A missing guest fails startup rather than every script request.
func (a *controlPlaneApp) openRoutingScripts(ctx context.Context) (*routingscript.Service, error) {
	engine, err := luabox.NewEngine(ctx)
	if err != nil {
		return nil, fmt.Errorf("open routing-script sandbox: %w", err)
	}
	a.engine = engine
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	scripts, err := routingscript.NewService(routingscript.Options{Store: db.New(a.pool), Tx: tx, Engine: engine})
	if err != nil {
		return nil, fmt.Errorf("build routing-script resource: %w", err)
	}
	return scripts, nil
}

// openQuotas builds the workspace quota and limit-profile resource.
func (a *controlPlaneApp) openQuotas() (*quota.Service, error) {
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	svc, err := quota.NewService(quota.Options{Store: db.New(a.pool), Tx: tx})
	if err != nil {
		return nil, fmt.Errorf("build quota resource: %w", err)
	}
	return svc, nil
}

// openForwarding builds the SMTP forward destination resource.
func (a *controlPlaneApp) openForwarding(controlPlane config.ControlPlane) (*forwarding.Service, error) {
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	svc, err := forwarding.NewService(forwarding.Options{
		Store: db.New(a.pool), Tx: tx, MailEnabled: controlPlane.PlatformMail.Enabled,
	})
	if err != nil {
		return nil, fmt.Errorf("build forwarding resource: %w", err)
	}
	return svc, nil
}

// openStorage builds the storage-integration resource and its Vault-backed secrets.
func (a *controlPlaneApp) openStorage(boot *config.Bootstrap) (*storage.Service, error) {
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	secretStore, err := secrets.NewVaultTenantResourceSecretStore(a.vault.Client(), boot.Vault.MountPath)
	if err != nil {
		return nil, fmt.Errorf("open storage integration secret store: %w", err)
	}
	svc, err := storage.NewService(storage.Options{
		Store: db.New(a.pool), Tx: tx, Secrets: secretStore, Logger: a.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("build storage-integration resource: %w", err)
	}
	return svc, nil
}

// openWebhooks builds the webhook endpoint resource and its Vault-backed secrets.
func (a *controlPlaneApp) openWebhooks(boot *config.Bootstrap, allowPrivate bool) (*webhook.Service, error) {
	store, err := secrets.NewVaultTenantResourceSecretStore(a.vault.Client(), boot.Vault.MountPath)
	if err != nil {
		return nil, fmt.Errorf("open webhook secret store: %w", err)
	}
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	svc, err := webhook.NewService(webhook.Options{
		Store: db.New(a.pool), Tx: tx, Secrets: store, AllowPrivate: allowPrivate, Logger: a.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("build webhook resource: %w", err)
	}
	return svc, nil
}

// openSMTPRelays builds the SMTP relay resource, which keeps each relay's credentials in OpenBao.
func (a *controlPlaneApp) openSMTPRelays(boot *config.Bootstrap) (*relay.Service, error) {
	secretStore, err := secrets.NewVaultTenantResourceSecretStore(a.vault.Client(), boot.Vault.MountPath)
	if err != nil {
		return nil, fmt.Errorf("open relay secret store: %w", err)
	}
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	relays, err := relay.NewService(relay.Options{Store: db.New(a.pool), Tx: tx, Secrets: secretStore, Logger: a.logger})
	if err != nil {
		return nil, fmt.Errorf("build SMTP relay resource: %w", err)
	}
	return relays, nil
}

// openRecipientSets builds the recipient-set resource, whose writes hold the workspace while they
// check its limits.
func (a *controlPlaneApp) openRecipientSets() (*recipientset.Service, error) {
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	recipientSets, err := recipientset.NewService(recipientset.Options{Store: db.New(a.pool), Tx: tx})
	if err != nil {
		return nil, fmt.Errorf("build recipient-set resource: %w", err)
	}
	return recipientSets, nil
}

// openSuppressions builds the suppression resource.
func (a *controlPlaneApp) openSuppressions() (*suppression.Service, error) {
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	svc, err := suppression.NewService(suppression.Options{
		Store: db.New(a.pool), Tx: tx, Projector: a.journal, Logger: a.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("build suppression resource: %w", err)
	}
	return svc, nil
}

// openInboundRoutes builds the inbound-route resource, which renders the TXT challenge and the
// inbound MX target a workspace publishes.
func (a *controlPlaneApp) openInboundRoutes(controlPlane config.ControlPlane) (*inboundroute.Service, error) {
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	routes, err := inboundroute.NewService(inboundroute.Options{
		Store: db.New(a.pool), Tx: tx,
		DNSConfig: dns.DomainDNSConfig{
			PlatformZone:        controlPlane.DNS.PlatformZone,
			InboundSMTPHostname: controlPlane.DNS.InboundSMTPHostname,
			RecordTTL:           recordTTL(controlPlane),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("build inbound-route resource: %w", err)
	}
	return routes, nil
}

// openCredentials builds the listener credential resource.
func (a *controlPlaneApp) openCredentials() (*credential.Service, error) {
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	svc, err := credential.NewService(credential.Options{Store: db.New(a.pool), Tx: tx})
	if err != nil {
		return nil, fmt.Errorf("build listener credential resource: %w", err)
	}
	return svc, nil
}

// openAutoReply builds the auto-reply template resource.
func (a *controlPlaneApp) openAutoReply() (*autoreply.Service, error) {
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	svc, err := autoreply.NewService(db.New(a.pool), tx)
	if err != nil {
		return nil, fmt.Errorf("build auto-reply template resource: %w", err)
	}
	return svc, nil
}

// openListeners builds the listener resource and its client notification consumers.
func (a *controlPlaneApp) openListeners() (*listener.Service, error) {
	consumers, err := a.notifyConsumers()
	if err != nil {
		return nil, fmt.Errorf("open notification consumers: %w", err)
	}
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	listeners, err := listener.NewService(listener.Options{
		Store: db.New(a.pool), Tx: tx, Notifications: consumers, Logger: a.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("build listener resource: %w", err)
	}
	return listeners, nil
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
	group.Go(func() error { return a.runJournal(ctx) })
	group.Go(func() error { return a.runReports(ctx) })
	group.Go(func() error { return a.runNotifyConvergence(ctx) })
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

// runJournal converges the pool streams, agent configurations, and suppression projection until
// the context ends. A failed sweep is logged and retried on its next tick; it never stops serving.
func (a *controlPlaneApp) runJournal(ctx context.Context) error {
	pools := time.NewTicker(poolConvergeInterval)
	defer pools.Stop()
	agents := time.NewTicker(agentConvergeInterval)
	defer agents.Stop()
	suppressions := time.NewTicker(suppressionConvergeInterval)
	defer suppressions.Stop()

	a.convergePools(ctx)
	a.convergeAgents(ctx)
	a.convergeSuppressions(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-pools.C:
			a.convergePools(ctx)
		case <-agents.C:
			a.convergeAgents(ctx)
		case <-suppressions.C:
			a.convergeSuppressions(ctx)
		}
	}
}

// convergePools reports each pass's summary at debug; only a failure is an error worth logging.
func (a *controlPlaneApp) convergePools(ctx context.Context) {
	summary, err := a.journal.ConvergePools(ctx)
	if err != nil {
		a.logger.ErrorContext(ctx, "converge pool streams failed", "summary", summary, "err", err)
		return
	}
	a.logger.DebugContext(ctx, "converged pool streams", "summary", summary)
}

func (a *controlPlaneApp) convergeAgents(ctx context.Context) {
	if _, err := a.journal.ConvergeAgents(ctx); err != nil {
		a.logger.ErrorContext(ctx, "converge agent configurations failed", "err", err)
	}
}

func (a *controlPlaneApp) convergeSuppressions(ctx context.Context) {
	if _, err := a.journal.ConvergeSuppressions(ctx); err != nil {
		a.logger.ErrorContext(ctx, "converge suppressions failed", "err", err)
	}
}

// runReports records agents' reports until the context ends.
func (a *controlPlaneApp) runReports(ctx context.Context) error {
	consumer, err := a.agents.StartReports(ctx, a.bus)
	if err != nil {
		return fmt.Errorf("start edge-agent report consumer: %w", err)
	}
	<-ctx.Done()
	consumer.Stop()
	return nil
}

// close releases what connect opened, newest first.
func (a *controlPlaneApp) close(ctx context.Context) {
	if a.mailAnalytics != nil {
		if err := a.mailAnalytics.Close(); err != nil {
			a.logger.Error("failed to close mail analytics store", "err", err)
		}
	}
	if a.engine != nil {
		if err := a.engine.Close(ctx); err != nil {
			a.logger.Error("failed to close routing-script sandbox", "err", err)
		}
	}
	if a.limiter != nil {
		a.limiter.Close()
	}
	a.closeBus()
	if a.valkey != nil {
		a.valkey.Close()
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
