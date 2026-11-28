package config

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	vaultapi "github.com/hashicorp/vault/api"

	"corbie.sh/secrets"
)

// ManagedVaultClient owns a Vault API client and, for AppRole authentication,
// keeps the token usable by renewing it or re-authenticating before the lease
// reaches its grace window.
type ManagedVaultClient struct {
	client *vaultapi.Client
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// NewManagedVaultClient connects to Vault with AppRole, renewing the token
// in the background. Without a role ID it returns a plain token client with
// no renewal. The caller owns Close.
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

	roleID := strings.TrimSpace(boot.Vault.RoleID)
	if roleID == "" {
		done := make(chan struct{})
		close(done)
		return &ManagedVaultClient{client: client, done: done}, nil
	}

	secret, err := loginAppRoleSecret(ctx, client, roleID, strings.TrimSpace(boot.Vault.SecretID))
	if err != nil {
		return nil, err
	}
	requireRenewable := !strings.EqualFold(strings.TrimSpace(boot.Env), "development")
	if err := validateManagedAppRoleSecret(secret, requireRenewable); err != nil {
		return nil, err
	}
	client.SetToken(secret.Auth.ClientToken)

	renewCtx, cancel := context.WithCancel(ctx)
	managed := &ManagedVaultClient{
		client: client,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	go managed.runAppRoleLifetime(renewCtx, boot.Vault, secret, requireRenewable)
	return managed, nil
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

func (m *ManagedVaultClient) runAppRoleLifetime(ctx context.Context, vc VaultBoot, initial *vaultapi.Secret, requireRenewable bool) {
	defer close(m.done)

	secret := initial
	retryDelay := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if secret == nil || secret.Auth == nil || strings.TrimSpace(secret.Auth.ClientToken) == "" {
			next, ok := m.retryAppRoleLogin(ctx, vc, retryDelay, requireRenewable)
			if !ok {
				return
			}
			secret = next
			retryDelay = time.Second
		}

		watcher, err := m.client.NewLifetimeWatcher(&vaultapi.LifetimeWatcherInput{
			Secret:    secret,
			Increment: vc.RenewIncrementSeconds,
		})
		if err != nil {
			next, ok := m.retryAppRoleLogin(ctx, vc, retryDelay, requireRenewable)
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
		next, ok := m.retryAppRoleLogin(ctx, vc, retryDelay, requireRenewable)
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

func (m *ManagedVaultClient) retryAppRoleLogin(ctx context.Context, vc VaultBoot, delay time.Duration, requireRenewable bool) (*vaultapi.Secret, bool) {
	for {
		if ctx.Err() != nil {
			return nil, false
		}
		secret, err := loginAppRoleSecret(ctx, m.client, strings.TrimSpace(vc.RoleID), strings.TrimSpace(vc.SecretID))
		if err == nil {
			if err := validateManagedAppRoleSecret(secret, requireRenewable); err != nil {
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return nil, false
				case <-timer.C:
					delay = nextVaultRetryDelay(delay)
				}
				continue
			}
			m.client.SetToken(secret.Auth.ClientToken)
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

func validateManagedAppRoleSecret(secret *vaultapi.Secret, requireRenewable bool) error {
	if secret == nil || secret.Auth == nil {
		return fmt.Errorf("approle login returned no auth info")
	}
	if secret.Auth.LeaseDuration <= 0 {
		return fmt.Errorf("approle login returned a token without a lease duration")
	}
	if requireRenewable && !secret.Auth.Renewable {
		return fmt.Errorf("approle login returned a non-renewable token")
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
	if roleID == "" && secretID != "" {
		return fmt.Errorf("config: VAULT_SECRET_ID requires VAULT_ROLE_ID")
	}
	if roleID != "" && secretID == "" {
		return fmt.Errorf("config: VAULT_SECRET_ID must be set when VAULT_ROLE_ID is set")
	}
	if roleID == "" && !strings.EqualFold(strings.TrimSpace(envName), "development") {
		return fmt.Errorf("config: VAULT_ROLE_ID and VAULT_SECRET_ID must be set when APP_ENV is not development")
	}
	if vc.RenewIncrementSeconds < 0 {
		return fmt.Errorf("config: VAULT_RENEW_INCREMENT_SECONDS must be non-negative")
	}
	return nil
}

// NewVaultClient authenticates a Vault API client using the supplied bootstrap
// parameters. Prefer NewManagedVaultClient for long-running services.
func NewVaultClient(ctx context.Context, vc VaultBoot) (*vaultapi.Client, error) {
	client, err := vaultapi.NewClient(vaultapi.DefaultConfig())
	if err != nil {
		return nil, fmt.Errorf("creating vault client: %w", err)
	}

	if vc.RoleID != "" {
		secret, err := loginAppRoleSecret(ctx, client, strings.TrimSpace(vc.RoleID), strings.TrimSpace(vc.SecretID))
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
	if resp == nil || resp.Auth == nil {
		return nil, fmt.Errorf("approle login returned no auth info")
	}
	if strings.TrimSpace(resp.Auth.ClientToken) == "" {
		return nil, fmt.Errorf("approle login returned an empty client token")
	}
	return resp, nil
}
