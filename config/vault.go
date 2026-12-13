// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	vaultapi "github.com/hashicorp/vault/api"
	kubernetesauth "github.com/hashicorp/vault/api/auth/kubernetes"

	"corbie.sh/secrets"
)

// ManagedVaultClient owns a Vault API client and, for AppRole or Kubernetes
// authentication, keeps the token usable by renewing it or logging in again
// before the lease reaches its grace window.
type ManagedVaultClient struct {
	client *vaultapi.Client
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// vaultAuth logs in with one Vault auth method. method names the method in
// error messages.
type vaultAuth struct {
	method string
	login  func(ctx context.Context, client *vaultapi.Client) (*vaultapi.Secret, error)
}

// vaultAuthFor returns the auth method vc configures. It reports false when
// neither is configured, so the client uses the token from VAULT_TOKEN.
func vaultAuthFor(vc VaultBoot) (vaultAuth, bool) {
	if role := strings.TrimSpace(vc.KubernetesRole); role != "" {
		mountPath := strings.TrimSpace(vc.KubernetesMountPath)
		tokenFile := strings.TrimSpace(vc.KubernetesTokenFile)
		return vaultAuth{method: "kubernetes", login: func(ctx context.Context, client *vaultapi.Client) (*vaultapi.Secret, error) {
			return loginKubernetesSecret(ctx, client, role, mountPath, tokenFile)
		}}, true
	}
	if roleID := strings.TrimSpace(vc.RoleID); roleID != "" {
		secretID := strings.TrimSpace(vc.SecretID)
		return vaultAuth{method: "approle", login: func(ctx context.Context, client *vaultapi.Client) (*vaultapi.Secret, error) {
			return loginAppRoleSecret(ctx, client, roleID, secretID)
		}}, true
	}
	return vaultAuth{}, false
}

// NewManagedVaultClient connects to Vault with Kubernetes auth or AppRole,
// renewing the token in the background. With neither configured it returns a
// plain token client with no renewal. The caller owns Close.
func NewManagedVaultClient(ctx context.Context, boot *Bootstrap) (*ManagedVaultClient, error) {
	if boot == nil {
		return nil, fmt.Errorf("config: bootstrap config is nil")
	}
	if err := validateVaultAuth(boot.Env, boot.Vault); err != nil {
		return nil, err
	}

	client, err := vaultapi.NewClient(vaultapi.DefaultConfig())
	if err != nil {
		return nil, fmt.Errorf("creating vault client: %w", err)
	}
	return startManagedVaultClient(ctx, client, boot)
}

// startManagedVaultClient logs client in with the method boot configures and
// starts the goroutine that keeps its token usable.
func startManagedVaultClient(ctx context.Context, client *vaultapi.Client, boot *Bootstrap) (*ManagedVaultClient, error) {
	auth, ok := vaultAuthFor(boot.Vault)
	if !ok {
		done := make(chan struct{})
		close(done)
		return &ManagedVaultClient{client: client, done: done}, nil
	}

	requireRenewable := !strings.EqualFold(strings.TrimSpace(boot.Env), "development")
	secret, err := loginManaged(ctx, client, auth, requireRenewable)
	if err != nil {
		return nil, err
	}

	renewCtx, cancel := context.WithCancel(ctx)
	managed := &ManagedVaultClient{
		client: client,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	go managed.runLifetime(renewCtx, auth, boot.Vault.RenewIncrementSeconds, secret, requireRenewable)
	return managed, nil
}

// loginManaged logs in, checks the token is one the lifetime loop can keep,
// and sets it on client.
func loginManaged(ctx context.Context, client *vaultapi.Client, auth vaultAuth, requireRenewable bool) (*vaultapi.Secret, error) {
	secret, err := auth.login(ctx, client)
	if err != nil {
		return nil, err
	}
	if err := validateManagedSecret(auth.method, secret, requireRenewable); err != nil {
		return nil, err
	}
	client.SetToken(secret.Auth.ClientToken)
	return secret, nil
}

// Client returns the underlying Vault API client, or nil when unset.
func (m *ManagedVaultClient) Client() *vaultapi.Client {
	if m == nil {
		return nil
	}
	return m.client
}

// Close stops token renewal and releases the managed Vault client. A nil
// client is a no-op.
func (m *ManagedVaultClient) Close() error {
	if m == nil {
		return nil
	}
	m.once.Do(func() {
		if m.cancel != nil {
			m.cancel()
		}
	})
	if m.done != nil {
		<-m.done
	}
	return nil
}

func (m *ManagedVaultClient) runLifetime(ctx context.Context, auth vaultAuth, increment int, initial *vaultapi.Secret, requireRenewable bool) {
	defer close(m.done)

	secret := initial
	retryDelay := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if secret == nil || secret.Auth == nil || strings.TrimSpace(secret.Auth.ClientToken) == "" {
			next, ok := m.retryLogin(ctx, auth, retryDelay, requireRenewable)
			if !ok {
				return
			}
			secret = next
			retryDelay = time.Second
		}

		watcher, err := m.client.NewLifetimeWatcher(&vaultapi.LifetimeWatcherInput{
			Secret:    secret,
			Increment: increment,
		})
		if err != nil {
			next, ok := m.retryLogin(ctx, auth, retryDelay, requireRenewable)
			if !ok {
				return
			}
			secret = next
			retryDelay = nextVaultRetryDelay(retryDelay)
			continue
		}

		renewed, ok := watchLifetime(ctx, watcher)
		if !ok {
			return
		}
		if renewed {
			retryDelay = time.Second
		}
		next, ok := m.retryLogin(ctx, auth, retryDelay, requireRenewable)
		if !ok {
			return
		}
		secret = next
		retryDelay = time.Second
	}
}

// watchLifetime runs watcher until renewal stops, reporting whether it renewed at least once. It
// returns ok false when ctx ends first. Either way the watcher is stopped.
func watchLifetime(ctx context.Context, watcher *vaultapi.LifetimeWatcher) (renewed, ok bool) {
	go watcher.Start()
	for {
		select {
		case <-ctx.Done():
			watcher.Stop()
			return renewed, false
		case <-watcher.RenewCh():
			renewed = true
		case doneErr := <-watcher.DoneCh():
			// Renewal stopped. The reason is deliberately not used: this branch
			// re-authenticates unconditionally, and the type has no logger to
			// report it to.
			_ = doneErr
			watcher.Stop()
			return renewed, true
		}
	}
}

// retryLogin logs in until it succeeds, backing off from delay between
// attempts. It returns false when ctx ends first.
func (m *ManagedVaultClient) retryLogin(ctx context.Context, auth vaultAuth, delay time.Duration, requireRenewable bool) (*vaultapi.Secret, bool) {
	for {
		if ctx.Err() != nil {
			return nil, false
		}
		secret, err := loginManaged(ctx, m.client, auth, requireRenewable)
		if err == nil {
			return secret, true
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, false
		case <-timer.C:
			delay = nextVaultRetryDelay(delay)
		}
	}
}

func validateManagedSecret(method string, secret *vaultapi.Secret, requireRenewable bool) error {
	if secret == nil || secret.Auth == nil {
		return fmt.Errorf("%s login returned no auth info", method)
	}
	if secret.Auth.LeaseDuration <= 0 {
		return fmt.Errorf("%s login returned a token without a lease duration", method)
	}
	if requireRenewable && !secret.Auth.Renewable {
		return fmt.Errorf("%s login returned a non-renewable token", method)
	}
	return nil
}

func nextVaultRetryDelay(delay time.Duration) time.Duration {
	if delay <= 0 {
		return time.Second
	}
	delay *= 2
	if delay > 30*time.Second {
		return 30 * time.Second
	}
	return delay
}

func validateVaultAuth(envName string, vc VaultBoot) error {
	roleID := strings.TrimSpace(vc.RoleID)
	secretID := strings.TrimSpace(vc.SecretID)
	kubernetesRole := strings.TrimSpace(vc.KubernetesRole)
	if err := validateOneVaultAuth(vc); err != nil {
		return err
	}
	if roleID == "" && secretID != "" {
		return fmt.Errorf("config: VAULT_SECRET_ID requires VAULT_ROLE_ID")
	}
	if roleID != "" && secretID == "" {
		return fmt.Errorf("config: VAULT_SECRET_ID must be set when VAULT_ROLE_ID is set")
	}
	if roleID == "" && kubernetesRole == "" && !strings.EqualFold(strings.TrimSpace(envName), "development") {
		return fmt.Errorf("config: VAULT_ROLE_ID and VAULT_SECRET_ID must be set when APP_ENV is not development, unless VAULT_KUBERNETES_ROLE is set")
	}
	if vc.RenewIncrementSeconds < 0 {
		return fmt.Errorf("config: VAULT_RENEW_INCREMENT_SECONDS must be non-negative")
	}
	return nil
}

// validateOneVaultAuth refuses a configuration that names both auth methods,
// since either choice would silently ignore the other.
func validateOneVaultAuth(vc VaultBoot) error {
	appRole := strings.TrimSpace(vc.RoleID) != "" || strings.TrimSpace(vc.SecretID) != ""
	if appRole && strings.TrimSpace(vc.KubernetesRole) != "" {
		return fmt.Errorf("config: set VAULT_KUBERNETES_ROLE or VAULT_ROLE_ID and VAULT_SECRET_ID, not both")
	}
	return nil
}

// NewVaultClient authenticates a Vault API client using the supplied bootstrap
// parameters, with Kubernetes auth, AppRole, or the token from VAULT_TOKEN.
// Prefer NewManagedVaultClient for long-running services.
func NewVaultClient(ctx context.Context, vc VaultBoot) (*vaultapi.Client, error) {
	if err := validateOneVaultAuth(vc); err != nil {
		return nil, err
	}
	client, err := vaultapi.NewClient(vaultapi.DefaultConfig())
	if err != nil {
		return nil, fmt.Errorf("creating vault client: %w", err)
	}

	if auth, ok := vaultAuthFor(vc); ok {
		secret, err := auth.login(ctx, client)
		if err != nil {
			return nil, err
		}
		client.SetToken(secret.Auth.ClientToken)
	}

	return client, nil
}

// ReadKVv2Secret reads a KV v2 secret and returns the raw data map.
func ReadKVv2Secret(ctx context.Context, client *vaultapi.Client, mountPath, secretPath string) (map[string]any, error) {
	if secretPath == "" {
		return nil, fmt.Errorf("vault secret path must be set")
	}

	mount := mountPath
	if mount == "" {
		mount = "secret"
	}

	secret, err := client.KVv2(mount).Get(ctx, secretPath)
	if err != nil {
		return nil, fmt.Errorf("reading kv2 %s: %w", mount, secrets.WrapReadError(secretPath, err))
	}
	if secret == nil || secret.Data == nil {
		return nil, fmt.Errorf("vault secret at %s/%s is empty: %w", mount, secretPath, secrets.ErrInvalid)
	}

	return secret.Data, nil
}

// loginAppRoleSecret performs an AppRole login and returns the auth secret.
func loginAppRoleSecret(ctx context.Context, client *vaultapi.Client, roleID, secretID string) (*vaultapi.Secret, error) {
	roleID = strings.TrimSpace(roleID)
	secretID = strings.TrimSpace(secretID)
	if roleID == "" {
		return nil, fmt.Errorf("approle login: role_id is required")
	}
	if secretID == "" {
		return nil, fmt.Errorf("approle login: secret_id is required")
	}
	data := map[string]any{
		"role_id":   roleID,
		"secret_id": secretID,
	}
	resp, err := client.Logical().WriteWithContext(ctx, "auth/approle/login", data)
	if err != nil {
		return nil, fmt.Errorf("approle login: %w", err)
	}
	return checkLoginResponse("approle", resp)
}

// loginKubernetesSecret logs in with the ServiceAccount token in tokenFile and
// returns the auth secret. It reads the file on every call because projected
// tokens rotate; empty mountPath and tokenFile take the Kubernetes defaults.
func loginKubernetesSecret(ctx context.Context, client *vaultapi.Client, role, mountPath, tokenFile string) (*vaultapi.Secret, error) {
	if mountPath == "" {
		mountPath = DefaultVaultKubernetesMountPath
	}
	if tokenFile == "" {
		tokenFile = DefaultVaultKubernetesTokenFile
	}
	jwt, err := readServiceAccountToken(tokenFile)
	if err != nil {
		return nil, err
	}
	auth, err := kubernetesauth.NewKubernetesAuth(role,
		kubernetesauth.WithMountPath(mountPath),
		kubernetesauth.WithServiceAccountToken(jwt))
	if err != nil {
		return nil, fmt.Errorf("kubernetes login: %w", err)
	}
	resp, err := auth.Login(ctx, client)
	if err != nil {
		return nil, fmt.Errorf("kubernetes login: %w", err)
	}
	return checkLoginResponse("kubernetes", resp)
}

// readServiceAccountToken reads the token itself rather than through the
// library's file option, so that an empty file is an error instead of a
// silent fallback to the default token path.
func readServiceAccountToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("kubernetes login: reading service account token: %w", err)
	}
	jwt := strings.TrimSpace(string(raw))
	if jwt == "" {
		return "", fmt.Errorf("kubernetes login: service account token file %s is empty", path)
	}
	return jwt, nil
}

func checkLoginResponse(method string, resp *vaultapi.Secret) (*vaultapi.Secret, error) {
	if resp == nil || resp.Auth == nil {
		return nil, fmt.Errorf("%s login returned no auth info", method)
	}
	if strings.TrimSpace(resp.Auth.ClientToken) == "" {
		return nil, fmt.Errorf("%s login returned an empty client token", method)
	}
	return resp, nil
}
