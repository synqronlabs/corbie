// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"uuid"

	"github.com/nats-io/nkeys"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"

	"corbie.sh/bus"
	"corbie.sh/bus/natskeys"
	"corbie.sh/config"
	"corbie.sh/kube"
	"corbie.sh/natsauth"
	"corbie.sh/store/spool"
)

const (
	natsService = "nats"
	// The hub's in-cluster service name and the CA the tier mounts.
	natsHubHost    = "nats"
	natsTierCAFile = "/etc/nats-ca-cert/ca.crt"
	natsAuthFile   = "auth.conf"
	natsClientFile = "auth-client.conf"
	natsCredsFile  = "credentials.env"
	natsDirMode    = 0o700
	natsFileMode   = 0o600

	// defaultSpoolMaxAge is the SPOOL object-store retention. It must outlast the
	// longest reader plus a day of margin (core/docs/design/delivery.md, "The spool"):
	// the 24 hour egress and archive task lifetime, the 25 hour raw-message download
	// token, and a day.
	defaultSpoolMaxAge = 96 * time.Hour
)

// natsCommand renders core's NATS users and the users a binary built on core adds
// (core/ARCHITECTURE.md, extension point 9).
func natsCommand(users []natsauth.ServiceUser) Command {
	return Command{
		Name:    natsService,
		Summary: "render NATS auth configuration and service credentials",
		Run: func(ctx context.Context, env Env, args []string) error {
			return runNats(ctx, env, args, users...)
		},
	}
}

// runNats renders the hub and client-tier authorization files and the service
// credential file. It is the first half of T21a: the Kubernetes and OpenBao
// writers consume the same values next.
func runNats(ctx context.Context, env Env, args []string, users ...natsauth.ServiceUser) error {
	fs := flag.NewFlagSet(natsService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	printKeys := fs.Bool("print-keys", false, "print callout key material, then exit")
	outputDir := fs.String("output-dir", "", "write auth.conf, auth-client.conf, and credentials.env here")
	envName := fs.String("env", "development", "stream profile environment")
	hubHost := fs.String("hub-host", natsHubHost, "hub host the client tier dials")
	caFile := fs.String("ca-file", natsTierCAFile, "CA file the client tier uses for the hub")
	hubURL := fs.String("hub-url", "nats://nats:4222", "hub URL written to the service credentials")
	tierURL := fs.String("tier-url", "nats://nats-client-headless:4222", "client tier URL written to the service credentials")
	spoolMaxAge := fs.Duration("spool-max-age", defaultSpoolMaxAge, "SPOOL object-store retention")
	spoolMaxBytes := fs.Int64("spool-max-bytes", 2<<30, "SPOOL object-store byte budget")
	ensurePool := fs.String("ensure-pool", "", "create these comma-separated pool egress streams and consumers after bootstrap")
	edgeAgent := fs.String("edge-agent", "", "seed this edge agent's configuration (with --edge-ip and --edge-pool)")
	edgeIP := fs.String("edge-ip", "", "the seeded edge agent's comma-separated public addresses")
	edgePool := fs.String("edge-pool", "", "the comma-separated pools the addresses belong to")
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, natsService)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := natsauth.ValidateServiceUsers(users); err != nil {
		return err
	}
	if *printKeys {
		return natskeys.WriteKeys(env.Stdout)
	}
	opts := natsRunOptions{
		hubHost: *hubHost, caFile: *caFile, hubURL: *hubURL, tierURL: *tierURL,
		spoolMaxAge: *spoolMaxAge, spoolMaxBytes: *spoolMaxBytes, ensurePool: *ensurePool,
		edgeAgent: *edgeAgent, edgeIP: *edgeIP, edgePool: *edgePool, users: users,
	}
	if strings.TrimSpace(*outputDir) != "" {
		profile, err := bus.StreamProfileForEnvironment(*envName)
		if err != nil {
			return err
		}
		credentials, err := natsauth.NewCredentials(users...)
		if err != nil {
			return err
		}
		if err := fillCallout(&credentials); err != nil {
			return err
		}
		return writeRendered(*outputDir, profile, credentials, opts, env)
	}
	return runNatsInCluster(ctx, env, opts)
}

func writeRendered(dir string, profile bus.StreamProfile, credentials natsauth.Credentials, opts natsRunOptions, env Env) error {
	hub, client, err := renderNATS(profile, credentials, opts.hubHost, opts.caFile, opts.users)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, natsDirMode); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	if err := writeSecretFile(filepath.Join(dir, natsAuthFile), hub); err != nil {
		return err
	}
	if err := writeSecretFile(filepath.Join(dir, natsClientFile), client); err != nil {
		return err
	}
	if err := writeSecretFile(filepath.Join(dir, natsCredsFile), credentialsFile(credentials, opts.users)); err != nil {
		return err
	}
	env.printf("wrote %s, %s, and %s\n", natsAuthFile, natsClientFile, natsCredsFile)
	return nil
}

// runNatsInCluster is the job path: preserve or create the credentials, write
// the auth Secrets and OpenBao paths, wait for both tiers, then bootstrap.
type natsRunOptions struct {
	hubHost       string
	caFile        string
	hubURL        string
	tierURL       string
	spoolMaxAge   time.Duration
	spoolMaxBytes int64
	ensurePool    string
	edgeAgent     string
	edgeIP        string
	edgePool      string
	users         []natsauth.ServiceUser
}

func runNatsInCluster(ctx context.Context, env Env, opts natsRunOptions) error {
	d, err := openNATSDeployment(ctx, opts.users)
	if err != nil {
		return err
	}
	defer func() { _ = d.vault.Close() }()
	hub, clientAuth, err := renderNATS(d.profile, d.credentials, opts.hubHost, opts.caFile, opts.users)
	if err != nil {
		return err
	}
	if err := writeOpenBao(ctx, d, opts); err != nil {
		return err
	}
	if err := writeKubeSecrets(ctx, d.client, hub, clientAuth, d.credentials, opts.users); err != nil {
		return err
	}
	return d.bootstrap(ctx, env, opts)
}

type natsDeployment struct {
	client      *kube.Client
	boot        *config.Bootstrap
	cfg         *config.App
	vault       *config.ManagedVaultClient
	provider    config.SecretProvider
	credentials natsauth.Credentials
	profile     bus.StreamProfile
}

func openNATSDeployment(ctx context.Context, users []natsauth.ServiceUser) (*natsDeployment, error) {
	client, err := kube.InCluster()
	if err != nil {
		return nil, err
	}
	boot, err := config.LoadBootstrap()
	if err != nil {
		return nil, fmt.Errorf("load bootstrap config: %w", err)
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	profile, err := bus.StreamProfileForEnvironment(boot.Env)
	if err != nil {
		return nil, err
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
	credentials, found, err := existingCredentials(ctx, client, users)
	if err == nil {
		// A first run generates every password; a later one keeps them and adds a new user's.
		if !found {
			credentials, err = natsauth.NewCredentials(users...)
		} else {
			err = natsauth.FillPasswords(&credentials, users...)
		}
	}
	if err != nil {
		_ = vault.Close()
		return nil, err
	}
	if err := fillCallout(&credentials); err != nil {
		_ = vault.Close()
		return nil, err
	}
	return &natsDeployment{
		client: client, boot: boot, cfg: cfg, vault: vault, provider: provider,
		credentials: credentials, profile: profile,
	}, nil
}

func renderNATS(profile bus.StreamProfile, credentials natsauth.Credentials, hubHost, caFile string, users []natsauth.ServiceUser) ([]byte, []byte, error) {
	var hub, client bytes.Buffer
	if err := natsauth.RenderHub(&hub, profile, credentials, users...); err != nil {
		return nil, nil, err
	}
	if err := natsauth.RenderClient(&client, credentials, hubHost, caFile); err != nil {
		return nil, nil, err
	}
	return hub.Bytes(), client.Bytes(), nil
}

func seedEdgeAgent(ctx context.Context, hub *bus.Client, opts natsRunOptions) error {
	agentID, err := uuid.Parse(opts.edgeAgent)
	if err != nil {
		return fmt.Errorf("seed edge agent: %w", err)
	}
	ips := strings.Split(opts.edgeIP, ",")
	pools := strings.Split(opts.edgePool, ",")
	if len(ips) == 0 || len(ips) != len(pools) {
		return fmt.Errorf("seed edge agent: --edge-ip and --edge-pool must list the same number of addresses")
	}
	agentIPs := make([]*events.AgentIP, 0, len(ips))
	for i, address := range ips {
		address = strings.TrimSpace(address)
		poolID, err := uuid.Parse(strings.TrimSpace(pools[i]))
		if err != nil {
			return fmt.Errorf("seed edge pool: %w", err)
		}
		if address == "" {
			return fmt.Errorf("seed edge agent: --edge-ip contains an empty address")
		}
		agentIPs = append(agentIPs, &events.AgentIP{
			PublicIp: address, PoolId: poolID.String(),
			Status: events.AgentIPStatus_AGENT_IP_STATUS_ACTIVE,
		})
	}
	payload, err := proto.Marshal(&events.EdgeAgentConfig{
		AgentId: agentID.String(), Generation: 1, Ips: agentIPs,
	})
	if err != nil {
		return fmt.Errorf("seed edge agent: encode: %w", err)
	}
	kv, err := hub.JetStream().KeyValue(ctx, bus.EdgeAgentsBucket)
	if err != nil {
		return fmt.Errorf("seed edge agent: open bucket: %w", err)
	}
	if _, err := kv.Put(ctx, bus.AgentConfigKey(agentID), payload); err != nil {
		return fmt.Errorf("seed edge agent: write: %w", err)
	}
	return nil
}

// bootstrap waits for both tiers and creates their streams, buckets, spool,
// and mirror.
func (d *natsDeployment) bootstrap(ctx context.Context, env Env, opts natsRunOptions) error {
	hubCfg, err := config.ResolveNATSSecrets(ctx, d.provider, natsService, d.cfg.NATS)
	if err != nil {
		return fmt.Errorf("resolve hub connection: %w", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := waitForEndpoint(waitCtx, hubCfg.URL); err != nil {
		return err
	}
	hubClient, err := bus.Connect(hubCfg.ConnectionConfig(d.cfg.Env))
	if err != nil {
		return fmt.Errorf("connect to hub: %w", err)
	}
	defer hubClient.Close()
	if err := d.bootstrapHub(ctx, hubClient, opts); err != nil {
		return err
	}
	tierCfg, err := config.ResolveNATSTierSecrets(ctx, d.provider, natsService, d.cfg.NATSTier)
	if err != nil {
		return fmt.Errorf("resolve tier connection: %w", err)
	}
	if !tierCfg.Configured() {
		env.printf("wrote NATS credentials and bootstrapped the hub; no client tier configured\n")
		return nil
	}
	if err := waitForEndpoint(waitCtx, tierCfg.URL); err != nil {
		return err
	}
	tierClient, err := bus.Connect(tierCfg.ConnectionConfig(d.cfg.Env))
	if err != nil {
		return fmt.Errorf("connect to client tier: %w", err)
	}
	defer tierClient.Close()
	mirror, err := bus.ClientNotifyMirrorSpecification(d.profile, tierCfg.OriginDomain)
	if err != nil {
		return err
	}
	if err := tierClient.BootstrapMirror(ctx, mirror); err != nil {
		return err
	}
	env.printf("wrote NATS credentials and bootstrapped the hub and client tier\n")
	return nil
}

func (d *natsDeployment) bootstrapHub(ctx context.Context, hubClient *bus.Client, opts natsRunOptions) error {
	if err := hubClient.BootstrapStreams(ctx); err != nil {
		return err
	}
	if err := hubClient.BootstrapBuckets(ctx); err != nil {
		return err
	}
	if err := spool.CreateBucket(ctx, hubClient.JetStream(), spool.BucketConfig{
		MaxAge: opts.spoolMaxAge, MaxBytes: opts.spoolMaxBytes, Replicas: d.profile.Replicas(),
	}); err != nil {
		return err
	}
	for _, raw := range strings.Split(opts.ensurePool, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		poolID, err := uuid.Parse(raw)
		if err != nil {
			return fmt.Errorf("ensure pool: %w", err)
		}
		if err := hubClient.EnsurePoolStream(ctx, poolID); err != nil {
			return err
		}
	}
	if opts.edgeAgent != "" {
		return seedEdgeAgent(ctx, hubClient, opts)
	}
	return nil
}

func fillCallout(c *natsauth.Credentials) error {
	var err error
	if c.IssuerSeed, c.IssuerPublic, err = ensureKey(c.IssuerSeed, "ISSUER_SEED", false); err != nil {
		return err
	}
	if c.XKeySeed, c.XKeyPublic, err = ensureKey(c.XKeySeed, "XKEY_SEED", true); err != nil {
		return err
	}
	if c.HubIssuerSeed, c.HubIssuerPublic, err = ensureKey(c.HubIssuerSeed, "HUB_ISSUER_SEED", false); err != nil {
		return err
	}
	if c.HubXKeySeed, c.HubXKeyPublic, err = ensureKey(c.HubXKeySeed, "HUB_XKEY_SEED", true); err != nil {
		return err
	}
	placeholder, err := nkeys.CreateUser()
	if err != nil {
		return fmt.Errorf("create hub placeholder user: %w", err)
	}
	if c.HubPlaceholderPublic, err = placeholder.PublicKey(); err != nil {
		return fmt.Errorf("read hub placeholder public key: %w", err)
	}
	return nil
}

// ensureKey reuses seed, then envName, and otherwise generates a pair.
func ensureKey(seed, envName string, curve bool) (string, string, error) {
	seed = strings.TrimSpace(seed)
	if seed == "" {
		seed = strings.TrimSpace(os.Getenv(envName))
	}
	if seed == "" {
		var pair nkeys.KeyPair
		var err error
		if curve {
			pair, err = nkeys.CreateCurveKeys()
		} else {
			pair, err = nkeys.CreateAccount()
		}
		if err != nil {
			return "", "", fmt.Errorf("create %s: %w", envName, err)
		}
		defer pair.Wipe()
		raw, err := pair.Seed()
		if err != nil {
			return "", "", fmt.Errorf("read %s seed: %w", envName, err)
		}
		seed = string(raw)
	}
	var pair nkeys.KeyPair
	var err error
	if curve {
		pair, err = nkeys.FromCurveSeed([]byte(seed))
	} else {
		pair, err = nkeys.FromSeed([]byte(seed))
	}
	if err != nil {
		return "", "", fmt.Errorf("read %s: %w", envName, err)
	}
	defer pair.Wipe()
	public, err := pair.PublicKey()
	if err != nil {
		return "", "", fmt.Errorf("read %s public key: %w", envName, err)
	}
	return seed, public, nil
}

// credentialsFile is the same shell-assignable shape Corbie's script wrote,
// so the existing population tooling and local scripts can read it.
func credentialsFile(c natsauth.Credentials, users []natsauth.ServiceUser) []byte {
	var b strings.Builder
	for _, name := range serviceUserNames(users) {
		key := strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
		fmt.Fprintf(&b, "%s_USERNAME=%s\n%s_PASSWORD=%s\n", key, name, key, c.Services[name])
	}
	fmt.Fprintf(&b, "NATS_CLIENT_TIER_PASSWORD=%s\n", c.ClientTier)
	fmt.Fprintf(&b, "NATS_BOOTSTRAP_TIER_PASSWORD=%s\n", c.BootstrapTier)
	fmt.Fprintf(&b, "NATS_CONTROL_PLANE_TIER_PASSWORD=%s\n", c.ControlPlaneTier)
	fmt.Fprintf(&b, "NATS_AUTH_CALLOUT_PASSWORD=%s\n", c.AuthCallout)
	fmt.Fprintf(&b, "NATS_AUTH_CALLOUT_ISSUER_SEED=%s\n", c.IssuerSeed)
	fmt.Fprintf(&b, "NATS_AUTH_CALLOUT_XKEY_SEED=%s\n", c.XKeySeed)
	fmt.Fprintf(&b, "NATS_HUB_AUTH_CALLOUT_PASSWORD=%s\n", c.HubCallout)
	fmt.Fprintf(&b, "NATS_HUB_AUTH_CALLOUT_ISSUER_SEED=%s\n", c.HubIssuerSeed)
	fmt.Fprintf(&b, "NATS_HUB_AUTH_CALLOUT_XKEY_SEED=%s\n", c.HubXKeySeed)
	return []byte(b.String())
}

// serviceUserNames is core's service users, then the added ones.
func serviceUserNames(users []natsauth.ServiceUser) []string {
	names := natsauth.ServiceNames()
	for _, u := range users {
		names = append(names, u.Name)
	}
	return names
}

func writeSecretFile(path string, data []byte) error {
	if err := os.WriteFile(path, data, natsFileMode); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
