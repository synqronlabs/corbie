package cli

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nats-io/nkeys"

	"corbie.sh/bus"
	"corbie.sh/bus/natskeys"
	"corbie.sh/natsauth"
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
)

func natsCommand() Command {
	return Command{
		Name:    natsService,
		Summary: "render NATS auth configuration and service credentials",
		Run:     runNats,
	}
}

// runNats renders the hub and client-tier authorization files and the service
// credential file. It is the first half of T21a: the Kubernetes and OpenBao
// writers consume the same values next.
func runNats(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(natsService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	printKeys := fs.Bool("print-keys", false, "print callout key material, then exit")
	outputDir := fs.String("output-dir", "", "write auth.conf, auth-client.conf, and credentials.env here")
	envName := fs.String("env", "development", "stream profile environment")
	hubHost := fs.String("hub-host", natsHubHost, "hub host the client tier dials")
	caFile := fs.String("ca-file", natsTierCAFile, "CA file the client tier uses for the hub")
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, natsService)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if *printKeys {
		return natskeys.WriteKeys(env.Stdout)
	}
	if strings.TrimSpace(*outputDir) == "" {
		return fmt.Errorf("%w: set --output-dir, or --print-keys to print key material", ErrUsage)
	}
	profile, err := bus.StreamProfileForEnvironment(*envName)
	if err != nil {
		return err
	}
	credentials, err := natsauth.NewCredentials()
	if err != nil {
		return err
	}
	seeds, err := calloutSeeds()
	if err != nil {
		return err
	}
	credentials.IssuerSeed, credentials.XKeySeed = seeds.issuerSeed, seeds.xkeySeed
	credentials.IssuerPublic, credentials.XKeyPublic = seeds.issuerPublic, seeds.xkeyPublic

	var hub, client bytes.Buffer
	if err := natsauth.RenderHub(&hub, profile, credentials); err != nil {
		return err
	}
	if err := natsauth.RenderClient(&client, credentials, *hubHost, *caFile); err != nil {
		return err
	}
	if err := os.MkdirAll(*outputDir, natsDirMode); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	if err := writeSecretFile(filepath.Join(*outputDir, natsAuthFile), hub.Bytes()); err != nil {
		return err
	}
	if err := writeSecretFile(filepath.Join(*outputDir, natsClientFile), client.Bytes()); err != nil {
		return err
	}
	if err := writeSecretFile(filepath.Join(*outputDir, natsCredsFile), credentialsFile(credentials)); err != nil {
		return err
	}
	env.printf("wrote %s, %s, and %s\n", natsAuthFile, natsClientFile, natsCredsFile)
	return nil
}

type calloutKeyMaterial struct {
	issuerSeed, issuerPublic string
	xkeySeed, xkeyPublic     string
}

// calloutSeeds reuses ISSUER_SEED and XKEY_SEED when set, so a re-render keeps
// the server configuration and the callout's stored seeds in step. With neither
// set it generates a fresh pair, which is only correct on first bootstrap.
func calloutSeeds() (calloutKeyMaterial, error) {
	issuerSeed := strings.TrimSpace(os.Getenv("ISSUER_SEED"))
	xkeySeed := strings.TrimSpace(os.Getenv("XKEY_SEED"))
	if (issuerSeed == "") != (xkeySeed == "") {
		return calloutKeyMaterial{}, fmt.Errorf("set both ISSUER_SEED and XKEY_SEED, or neither")
	}
	var material calloutKeyMaterial
	if issuerSeed == "" {
		issuer, err := nkeys.CreateAccount()
		if err != nil {
			return calloutKeyMaterial{}, fmt.Errorf("create issuer key: %w", err)
		}
		defer issuer.Wipe()
		seed, err := issuer.Seed()
		if err != nil {
			return calloutKeyMaterial{}, fmt.Errorf("read issuer seed: %w", err)
		}
		issuerSeed = string(seed)
	}
	if xkeySeed == "" {
		xkey, err := nkeys.CreateCurveKeys()
		if err != nil {
			return calloutKeyMaterial{}, fmt.Errorf("create xkey: %w", err)
		}
		defer xkey.Wipe()
		seed, err := xkey.Seed()
		if err != nil {
			return calloutKeyMaterial{}, fmt.Errorf("read xkey seed: %w", err)
		}
		xkeySeed = string(seed)
	}
	issuer, err := nkeys.FromSeed([]byte(issuerSeed))
	if err != nil {
		return calloutKeyMaterial{}, fmt.Errorf("read issuer seed: %w", err)
	}
	defer issuer.Wipe()
	xkey, err := nkeys.FromCurveSeed([]byte(xkeySeed))
	if err != nil {
		return calloutKeyMaterial{}, fmt.Errorf("read xkey seed: %w", err)
	}
	defer xkey.Wipe()
	if material.issuerPublic, err = issuer.PublicKey(); err != nil {
		return calloutKeyMaterial{}, fmt.Errorf("read issuer public key: %w", err)
	}
	if material.xkeyPublic, err = xkey.PublicKey(); err != nil {
		return calloutKeyMaterial{}, fmt.Errorf("read xkey public key: %w", err)
	}
	material.issuerSeed, material.xkeySeed = issuerSeed, xkeySeed
	return material, nil
}

// credentialsFile is the same shell-assignable shape mxRaven's script wrote,
// so the existing population tooling and local scripts can read it.
func credentialsFile(c natsauth.Credentials) []byte {
	var b strings.Builder
	for _, name := range natsauth.ServiceNames() {
		key := strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
		fmt.Fprintf(&b, "%s_USERNAME=%s\n%s_PASSWORD=%s\n", key, name, key, c.Services[name])
	}
	fmt.Fprintf(&b, "NATS_CLIENT_TIER_PASSWORD=%s\n", c.ClientTier)
	fmt.Fprintf(&b, "NATS_BOOTSTRAP_TIER_PASSWORD=%s\n", c.BootstrapTier)
	fmt.Fprintf(&b, "NATS_CONTROL_PLANE_TIER_PASSWORD=%s\n", c.ControlPlaneTier)
	fmt.Fprintf(&b, "NATS_AUTH_CALLOUT_PASSWORD=%s\n", c.AuthCallout)
	fmt.Fprintf(&b, "NATS_AUTH_CALLOUT_ISSUER_SEED=%s\n", c.IssuerSeed)
	fmt.Fprintf(&b, "NATS_AUTH_CALLOUT_XKEY_SEED=%s\n", c.XKeySeed)
	return []byte(b.String())
}

func writeSecretFile(path string, data []byte) error {
	if err := os.WriteFile(path, data, natsFileMode); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
