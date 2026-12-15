// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"corbie.sh/kube"
	"corbie.sh/natsauth"
)

const (
	// Kubernetes Secret names, not credentials.
	natsAuthSecretName    = "nats-auth-config"        //nolint:gosec // G101: a Secret name.
	natsClientAuthSecret  = "nats-client-auth-config" //nolint:gosec // G101: a Secret name.
	natsCredentialsSecret = "nats-client-credentials" //nolint:gosec // G101: a Secret name.
	// natsCASecretName holds only the runtime CA. Both NATS tiers and every service mount it, so
	// none of them needs the hub's private key (nats-server-tls) to verify the hub.
	natsCASecretName = "nats-ca"
	// natsJobCAFile is where the job mounts the hub certificate's ca.crt.
	natsJobCAFile = "/etc/nats/ca.crt"
)

// existingCredentials reads the credential Secret so a reconcile or a second
// run preserves passwords and seeds instead of rotating them.
func existingCredentials(ctx context.Context, client *kube.Client, users []natsauth.ServiceUser) (natsauth.Credentials, bool, error) {
	secret, found, err := client.Get(ctx, natsCredentialsSecret)
	if err != nil || !found {
		return natsauth.Credentials{}, false, err
	}
	c, err := credentialsFromSecret(secret, users)
	return c, err == nil, err
}

// credentialsFromSecret reads the stored credentials. A service password the Secret does not hold
// is left empty for natsauth.FillPasswords, whether the service is core's or an added user: a
// release that adds a core service must carry an existing deployment forward, not refuse it. The tier,
// callout passwords, and callout seeds are required, because generating new ones would break the
// running servers' configuration.
func credentialsFromSecret(secret kube.Secret, users []natsauth.ServiceUser) (natsauth.Credentials, error) {
	c := natsauth.Credentials{Services: make(map[string]string, len(natsauth.ServiceNames())+len(users))}
	for _, name := range natsauth.ServiceNames() {
		c.Services[name] = strings.TrimSpace(string(secret[strings.ToUpper(name)+"_PASSWORD"]))
	}
	for _, u := range users {
		c.Services[u.Name] = strings.TrimSpace(string(secret[strings.ToUpper(u.Name)+"_PASSWORD"]))
	}
	for _, field := range []struct {
		key    string
		target *string
	}{
		{"NATS_CLIENT_TIER_PASSWORD", &c.ClientTier},
		{"NATS_BOOTSTRAP_TIER_PASSWORD", &c.BootstrapTier},
		{"NATS_CONTROL_PLANE_TIER_PASSWORD", &c.ControlPlaneTier},
		{"NATS_AUTH_CALLOUT_PASSWORD", &c.AuthCallout},
		{"NATS_AUTH_CALLOUT_ISSUER_SEED", &c.IssuerSeed},
		{"NATS_AUTH_CALLOUT_XKEY_SEED", &c.XKeySeed},
		{"NATS_HUB_AUTH_CALLOUT_PASSWORD", &c.HubCallout},
		{"NATS_HUB_AUTH_CALLOUT_ISSUER_SEED", &c.HubIssuerSeed},
		{"NATS_HUB_AUTH_CALLOUT_XKEY_SEED", &c.HubXKeySeed},
	} {
		*field.target = strings.TrimSpace(string(secret[field.key]))
		if *field.target == "" {
			return natsauth.Credentials{}, fmt.Errorf("nats: %s is missing %s", natsCredentialsSecret, field.key)
		}
	}
	return c, nil
}

func writeKubeSecrets(ctx context.Context, client *kube.Client, hub, clientAuth []byte, c natsauth.Credentials, users []natsauth.ServiceUser) error {
	if err := client.Upsert(ctx, natsAuthSecretName, kube.Secret{"auth.conf": hub}); err != nil {
		return err
	}
	if err := client.Upsert(ctx, natsClientAuthSecret, kube.Secret{"auth.conf": clientAuth}); err != nil {
		return err
	}
	if err := client.Upsert(ctx, natsCredentialsSecret, credentialsData(c, users...)); err != nil {
		return err
	}
	ca, err := os.ReadFile(natsJobCAFile)
	if err != nil {
		return fmt.Errorf("read the hub CA: %w", err)
	}
	return client.Upsert(ctx, natsCASecretName, kube.Secret{"ca.crt": ca})
}

func credentialsData(c natsauth.Credentials, users ...natsauth.ServiceUser) kube.Secret {
	data := kube.Secret{}
	for _, name := range serviceUserNames(users) {
		key := strings.ToUpper(name)
		data[key+"_USERNAME"] = []byte(name)
		data[key+"_PASSWORD"] = []byte(c.Services[name])
	}
	values := map[string]string{
		"NATS_CLIENT_TIER_PASSWORD":         c.ClientTier,
		"NATS_BOOTSTRAP_TIER_PASSWORD":      c.BootstrapTier,
		"NATS_CONTROL_PLANE_TIER_PASSWORD":  c.ControlPlaneTier,
		"NATS_AUTH_CALLOUT_PASSWORD":        c.AuthCallout,
		"NATS_AUTH_CALLOUT_ISSUER_SEED":     c.IssuerSeed,
		"NATS_AUTH_CALLOUT_XKEY_SEED":       c.XKeySeed,
		"NATS_HUB_AUTH_CALLOUT_PASSWORD":    c.HubCallout,
		"NATS_HUB_AUTH_CALLOUT_ISSUER_SEED": c.HubIssuerSeed,
		"NATS_HUB_AUTH_CALLOUT_XKEY_SEED":   c.HubXKeySeed,
	}
	for key, value := range values {
		data[key] = []byte(value)
	}
	return data
}

// writeOpenBao writes the service credential paths the configuration already
// references. It is idempotent; a failed path fails the job before bootstrap.
func writeOpenBao(ctx context.Context, d *natsDeployment, opts natsRunOptions) error {
	mount := strings.TrimSpace(d.boot.Vault.MountPath)
	if mount == "" {
		mount = "secret"
	}
	kv := d.vault.Client().KVv2(mount)
	return writeOpenBaoPaths(ctx, func(ctx context.Context, path string, data map[string]any) error {
		if _, err := kv.Put(ctx, path, data); err != nil {
			return fmt.Errorf("write %s/%s: %w", mount, path, err)
		}
		return nil
	}, d.credentials, opts.hubURL, opts.tierURL, opts.users...)
}

type putSecretFunc func(context.Context, string, map[string]any) error

func writeOpenBaoPaths(ctx context.Context, put putSecretFunc, c natsauth.Credentials, hubURL, tierURL string, users ...natsauth.ServiceUser) error {
	write := func(path string, data map[string]any) error { return put(ctx, path, data) }
	for _, name := range serviceUserNames(users) {
		if err := write("services/"+name+"/nats", map[string]any{
			"url": hubURL, "username": name, "password": c.Services[name],
		}); err != nil {
			return err
		}
	}
	if err := write("services/nats/nats_client_tier", map[string]any{
		"url": tierURL, "username": "nats-bootstrap-tier", "password": c.BootstrapTier,
	}); err != nil {
		return err
	}
	if err := write("services/controlplane/nats_client_tier", map[string]any{
		"url": tierURL, "username": "nats-control-plane-tier", "password": c.ControlPlaneTier,
	}); err != nil {
		return err
	}
	if err := write("services/natscallout/nats", map[string]any{
		"url": tierURL, "username": "nats-auth-callout", "password": c.AuthCallout,
	}); err != nil {
		return err
	}
	if err := write("services/natscallout/keys", map[string]any{
		"issuer_seed": c.IssuerSeed, "xkey_seed": c.XKeySeed,
	}); err != nil {
		return err
	}
	return write("services/natscallout/hub", map[string]any{
		"url": hubURL, "username": "nats-auth-callout", "password": c.HubCallout,
		"issuer_seed": c.HubIssuerSeed, "xkey_seed": c.HubXKeySeed,
	})
}

// waitForEndpoint waits until a TCP connection to the NATS URL succeeds, or
// the context ends.
func waitForEndpoint(ctx context.Context, rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("nats: invalid endpoint %q", rawURL)
	}
	host := parsed.Host
	if !strings.Contains(host, ":") {
		host = net.JoinHostPort(host, "4222")
	}
	for {
		dialer := &net.Dialer{Timeout: 2 * time.Second}
		conn, err := dialer.DialContext(ctx, "tcp", host)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("nats: waiting for %s: %w", host, ctx.Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
}
