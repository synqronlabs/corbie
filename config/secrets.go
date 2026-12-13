// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"os"
	"strings"

	vaultapi "github.com/hashicorp/vault/api"
	yamlv3 "gopkg.in/yaml.v3"
)

// SecretRef points at one field inside a provider-backed secret object. Runtime
// services resolve these references through a SecretProvider instead of carrying
// raw sensitive values in App.
// SecretRef points at one Vault KV field, with {service} templating for
// per-service paths. An empty Path and Field means no secret is configured.
type SecretRef struct {
	Path  string `koanf:"path"`
	Field string `koanf:"field"`
}

// IsZero reports whether no secret reference is configured.
func (r SecretRef) IsZero() bool {
	return strings.TrimSpace(r.Path) == "" && strings.TrimSpace(r.Field) == ""
}

func (r SecretRef) normalized(serviceName string) (SecretRef, error) {
	r.Path = strings.Trim(strings.TrimSpace(strings.ReplaceAll(r.Path, "{service}", strings.TrimSpace(serviceName))), "/")
	r.Field = strings.TrimSpace(r.Field)
	if r.Path == "" {
		return r, fmt.Errorf("secret ref path must not be empty")
	}
	if r.Field == "" {
		return r, fmt.Errorf("secret ref field must not be empty")
	}
	return r, nil
}

// SecretProvider resolves service-level secret references. It intentionally
// exposes whole-secret reads as well as scalar reads because some service
// secrets, such as TLS material, are multi-field objects.
type SecretProvider interface {
	ReadSecret(ctx context.Context, ref SecretRef, serviceName string) (string, error)
	ReadSecretData(ctx context.Context, path, serviceName string) (map[string]any, error)
}

// NewRuntimeSecretProvider returns the service-level secret provider for the
// current environment. Development uses a local YAML file; all other
// environments use Vault KV v2.
func NewRuntimeSecretProvider(ctx context.Context, boot *Bootstrap) (SecretProvider, error) {
	return NewRuntimeSecretProviderWithVaultClient(ctx, boot, nil)
}

// NewRuntimeSecretProviderWithVaultClient returns the runtime secret provider,
// reusing client for non-development Vault-backed secrets when supplied.
func NewRuntimeSecretProviderWithVaultClient(ctx context.Context, boot *Bootstrap, client *vaultapi.Client) (SecretProvider, error) {
	if boot == nil {
		return nil, fmt.Errorf("config: bootstrap config is nil")
	}
	if boot.Env == "development" {
		path := strings.TrimSpace(boot.LocalSecretFile)
		if path == "" {
			path = "config.local.secrets.yaml"
		}
		return NewLocalSecretProvider(path)
	}
	if client != nil {
		return NewVaultSecretProvider(client, boot.Vault.MountPath), nil
	}
	managed, err := NewManagedVaultClient(ctx, boot)
	if err != nil {
		return nil, err
	}
	return &VaultSecretProvider{client: managed.Client(), mountPath: boot.Vault.MountPath, managed: managed}, nil
}

// VaultSecretProvider reads service-level secrets from Vault KV v2.
type VaultSecretProvider struct {
	client    *vaultapi.Client
	mountPath string
	managed   *ManagedVaultClient
}

// NewVaultSecretProvider returns a Vault KV v2-backed secret provider. The
// client stays owned by the caller; mount defaults apply at read time.
func NewVaultSecretProvider(client *vaultapi.Client, mountPath string) *VaultSecretProvider {
	return &VaultSecretProvider{client: client, mountPath: mountPath}
}

// CloseSecretProvider closes the provider when it owns closeable resources.
// A nil provider or one without Close is a no-op returning nil.
func CloseSecretProvider(provider SecretProvider) error {
	if provider == nil {
		return nil
	}
	closer, ok := provider.(interface{ Close() error })
	if !ok {
		return nil
	}
	return closer.Close()
}

// Close releases the managed Vault client's renewal goroutine, if any. A
// nil provider or unmanaged client is a no-op.
func (p *VaultSecretProvider) Close() error {
	if p == nil || p.managed == nil {
		return nil
	}
	return p.managed.Close()
}

// VaultHealth checks the Vault token validity for readiness reporting. An
// unconfigured provider reports an error.
func (p *VaultSecretProvider) VaultHealth(ctx context.Context) error {
	if p == nil || p.client == nil {
		return fmt.Errorf("vault secret provider is not configured")
	}
	if _, err := p.client.Logical().ReadWithContext(ctx, "auth/token/lookup-self"); err != nil {
		return fmt.Errorf("vault token lookup: %w", err)
	}
	return nil
}

// ReadSecret resolves one templated secret reference to its string value.
// Missing paths or fields return an error.
func (p *VaultSecretProvider) ReadSecret(ctx context.Context, ref SecretRef, serviceName string) (string, error) {
	ref, err := ref.normalized(serviceName)
	if err != nil {
		return "", err
	}
	data, err := p.ReadSecretData(ctx, ref.Path, serviceName)
	if err != nil {
		return "", err
	}
	return secretMapString(data, ref.Field, ref.Path)
}

// ReadSecretData reads the full secret map at a templated Vault path for
// callers that need multiple fields.
func (p *VaultSecretProvider) ReadSecretData(ctx context.Context, path, serviceName string) (map[string]any, error) {
	path = strings.Trim(strings.TrimSpace(strings.ReplaceAll(path, "{service}", strings.TrimSpace(serviceName))), "/")
	if path == "" {
		return nil, fmt.Errorf("vault secret path must be set")
	}
	mount := strings.TrimSpace(p.mountPath)
	if mount == "" {
		mount = "secret"
	}
	return ReadKVv2Secret(ctx, p.client, mount, path)
}

// LocalSecretProvider reads a gitignored development secret file whose shape
// mirrors Vault paths, e.g. services/control-plane/database => dsn.
type LocalSecretProvider struct {
	data map[string]any
	path string
}

// NewLocalSecretProvider loads the gitignored development secret file,
// defaulting to config.local.secrets.yaml. A missing or empty file yields
// an empty provider instead of an error.
func NewLocalSecretProvider(path string) (*LocalSecretProvider, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "config.local.secrets.yaml"
	}
	provider := &LocalSecretProvider{data: map[string]any{}, path: path}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return provider, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: read local secret file %q: %w", path, err)
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return provider, nil
	}
	if err := yamlv3.Unmarshal(b, &provider.data); err != nil {
		return nil, fmt.Errorf("config: parse local secret file %q: %w", path, err)
	}
	return provider, nil
}

// ReadSecret resolves one templated secret reference against the local
// file. Missing paths or fields return an error.
func (p *LocalSecretProvider) ReadSecret(ctx context.Context, ref SecretRef, serviceName string) (string, error) {
	_ = ctx
	ref, err := ref.normalized(serviceName)
	if err != nil {
		return "", err
	}
	data, err := p.ReadSecretData(ctx, ref.Path, serviceName)
	if err != nil {
		return "", err
	}
	return secretMapString(data, ref.Field, ref.Path)
}

// ReadSecretData reads the full secret map at a templated local path for
// callers that need multiple fields.
func (p *LocalSecretProvider) ReadSecretData(ctx context.Context, path, serviceName string) (map[string]any, error) {
	_ = ctx
	path = strings.Trim(strings.TrimSpace(strings.ReplaceAll(path, "{service}", strings.TrimSpace(serviceName))), "/")
	if path == "" {
		return nil, fmt.Errorf("local secret path must be set")
	}
	raw := any(p.data)
	for segment := range strings.SplitSeq(path, "/") {
		segment = strings.TrimSpace(segment)
		if segment == "" {
			continue
		}
		next, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("config: local secret %q is not an object in %s", path, p.path)
		}
		raw, ok = next[segment]
		if !ok {
			return nil, fmt.Errorf("config: local secret %q is missing in %s", path, p.path)
		}
	}
	data, ok := raw.(map[string]any)
	if !ok || data == nil {
		return nil, fmt.Errorf("config: local secret %q is not an object in %s", path, p.path)
	}
	return data, nil
}

func secretMapString(data map[string]any, field, path string) (string, error) {
	raw, ok := data[field]
	if !ok {
		return "", fmt.Errorf("secret field %q missing at %q", field, path)
	}
	switch value := raw.(type) {
	case string:
		value = strings.TrimSpace(value)
		if value == "" {
			return "", fmt.Errorf("secret field %q at %q is empty", field, path)
		}
		return value, nil
	default:
		return "", fmt.Errorf("secret field %q at %q must be a string", field, path)
	}
}

// ReadTLSSecret reads a TLS certificate and key map from the secret provider
// for service listeners.
func ReadTLSSecret(ctx context.Context, provider SecretProvider, serviceName, path string) (map[string]any, error) {
	if provider == nil {
		return nil, fmt.Errorf("config: secret provider is nil")
	}
	return provider.ReadSecretData(ctx, path, serviceName)
}
