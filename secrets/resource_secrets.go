// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package secrets

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"uuid"

	vaultapi "github.com/hashicorp/vault/api"
)

// SMTPRelaySecret carries SMTP relay credentials stored in Vault. It is
// server-side only and never returned to browser clients.
type SMTPRelaySecret struct {
	Host     string
	Port     int
	Username string
	Password string
}

// StorageIntegrationSecret carries object-storage credentials stored in
// Vault. It is server-side only and never returned to browser clients.
type StorageIntegrationSecret struct {
	AccessKey      string
	SecretKey      string
	BucketName     string
	Region         string
	EndpointURL    string
	ForcePathStyle bool
}

// DisplayEndpointURL is the endpoint URL without any user information, for showing the
// configuration back. An endpoint stored before user information was refused may carry a password
// in the URL; it stays in OpenBao and is never shown. An endpoint that does not parse is not shown.
func (s StorageIntegrationSecret) DisplayEndpointURL() string {
	if s.EndpointURL == "" {
		return ""
	}
	parsed, err := url.Parse(s.EndpointURL)
	if err != nil {
		return ""
	}
	parsed.User = nil
	return parsed.String()
}

// WebhookEndpointSecret carries the webhook signing secret and key ID stored
// in Vault. It is server-side only and never returned to browser clients.
type WebhookEndpointSecret struct {
	SigningSecret string
	SigningKID    string
}

// PutIdentityProviderSecret writes a tenant identity-provider secret to
// Vault, returning a versioned reference for durable storage.
func (s *VaultTenantResourceSecretStore) PutIdentityProviderSecret(ctx context.Context, tenantID uuid.UUID, secretRef string, secret map[string]string) (string, error) {
	path, _ := resolveVaultSecretRef(identityProviderSecretVaultPath(tenantID, secretRef), secretRef)
	payload := make(map[string]any, len(secret))
	for key, value := range secret {
		payload[key] = value
	}
	written, err := s.client.KVv2(s.mountPath).Put(ctx, path, payload)
	if err != nil {
		return "", fmt.Errorf("control plane: write identity provider secret to vault %q: %w", path, err)
	}
	return versionedVaultSecretRef(path, written), nil
}

// GetIdentityProviderSecret reads a tenant identity-provider secret from
// Vault by reference. Missing or invalid secrets return an error.
func (s *VaultTenantResourceSecretStore) GetIdentityProviderSecret(ctx context.Context, tenantID uuid.UUID, secretRef string) (map[string]string, error) {
	path, version := resolveVaultSecretRef(identityProviderSecretVaultPath(tenantID, secretRef), secretRef)
	data, err := s.readSecret(ctx, path, version)
	if err != nil {
		return nil, err
	}
	secret := make(map[string]string, len(data))
	for key, raw := range data {
		value, err := optionalVaultString(data, key)
		if err != nil {
			return nil, fmt.Errorf("control plane: read identity provider secret from vault %q: %w", path, err)
		}
		if raw == nil {
			continue
		}
		secret[key] = value
	}
	return secret, nil
}

// VaultTenantResourceSecretStore persists tenant-owned integration secrets
// (SMTP relays, storage, webhooks, identity providers) in Vault KV v2 under
// tenant-scoped paths. Use NewVaultTenantResourceSecretStore to construct.
type VaultTenantResourceSecretStore struct {
	client    *vaultapi.Client
	mountPath string
}

// DeletePath removes all versions and metadata for an internal Vault reference.
func (s *VaultTenantResourceSecretStore) DeletePath(ctx context.Context, secretRef string) error {
	path, _ := resolveVaultSecretRef(secretRef, secretRef)
	return WrapDeleteError(path, s.client.KVv2(s.mountPath).DeleteMetadata(ctx, path))
}

// NewVaultTenantResourceSecretStore returns a Vault-backed tenant secret
// store. A nil client returns an error; an empty mount defaults to secret.
func NewVaultTenantResourceSecretStore(client *vaultapi.Client, mountPath string) (*VaultTenantResourceSecretStore, error) {
	if client == nil {
		return nil, fmt.Errorf("control plane: vault client is nil")
	}
	mountPath = strings.TrimSpace(mountPath)
	if mountPath == "" {
		mountPath = "secret"
	}
	return &VaultTenantResourceSecretStore{client: client, mountPath: mountPath}, nil
}

// PutSMTPRelay writes a tenant SMTP relay secret to Vault, returning a
// versioned reference for durable storage.
func (s *VaultTenantResourceSecretStore) PutSMTPRelay(ctx context.Context, tenantID uuid.UUID, relayRef string, secret SMTPRelaySecret) (string, error) {
	path, _ := resolveVaultSecretRef(smtpRelayVaultPath(tenantID, relayRef), relayRef)
	written, err := s.client.KVv2(s.mountPath).Put(ctx, path, map[string]any{
		"host":     secret.Host,
		"port":     strconv.Itoa(secret.Port),
		"username": secret.Username,
		"password": secret.Password,
	})
	if err != nil {
		return "", fmt.Errorf("control plane: write smtp relay secret to vault %q: %w", path, err)
	}
	return versionedVaultSecretRef(path, written), nil
}

// GetSMTPRelay reads a tenant SMTP relay secret from Vault by reference.
func (s *VaultTenantResourceSecretStore) GetSMTPRelay(ctx context.Context, tenantID uuid.UUID, relayRef string) (SMTPRelaySecret, error) {
	path, version := resolveVaultSecretRef(smtpRelayVaultPath(tenantID, relayRef), relayRef)
	data, err := s.readSecret(ctx, path, version)
	if err != nil {
		return SMTPRelaySecret{}, err
	}
	port, err := requiredVaultInt(data, "port")
	if err != nil {
		return SMTPRelaySecret{}, fmt.Errorf("control plane: read smtp relay secret from vault %q: %w", path, err)
	}
	host, err := requiredVaultString(data, "host")
	if err != nil {
		return SMTPRelaySecret{}, fmt.Errorf("control plane: read smtp relay secret from vault %q: %w", path, err)
	}
	username, err := requiredVaultString(data, "username")
	if err != nil {
		return SMTPRelaySecret{}, fmt.Errorf("control plane: read smtp relay secret from vault %q: %w", path, err)
	}
	password, err := requiredVaultString(data, "password")
	if err != nil {
		return SMTPRelaySecret{}, fmt.Errorf("control plane: read smtp relay secret from vault %q: %w", path, err)
	}
	return SMTPRelaySecret{
		Host:     host,
		Port:     port,
		Username: username,
		Password: password,
	}, nil
}

// DeleteSMTPRelay removes a tenant SMTP relay secret from Vault. Missing
// secrets are treated as success for idempotent teardown.
func (s *VaultTenantResourceSecretStore) DeleteSMTPRelay(ctx context.Context, tenantID uuid.UUID, relayRef string) error {
	path, _ := resolveVaultSecretRef(smtpRelayVaultPath(tenantID, relayRef), relayRef)
	if err := WrapDeleteError(path, s.client.KVv2(s.mountPath).DeleteMetadata(ctx, path)); err != nil {
		return fmt.Errorf("control plane: delete smtp relay secret: %w", err)
	}
	return nil
}

// PutStorageIntegration writes a tenant storage-integration secret to Vault,
// returning a versioned reference for durable storage.
func (s *VaultTenantResourceSecretStore) PutStorageIntegration(ctx context.Context, tenantID uuid.UUID, storageRef string, secret StorageIntegrationSecret) (string, error) {
	path, _ := resolveVaultSecretRef(storageIntegrationVaultPath(tenantID, storageRef), storageRef)
	written, err := s.client.KVv2(s.mountPath).Put(ctx, path, map[string]any{
		"access_key":       secret.AccessKey,
		"secret_key":       secret.SecretKey,
		"bucket_name":      secret.BucketName,
		"region":           secret.Region,
		"endpoint_url":     secret.EndpointURL,
		"force_path_style": secret.ForcePathStyle,
	})
	if err != nil {
		return "", fmt.Errorf("control plane: write storage integration secret to vault %q: %w", path, err)
	}
	return versionedVaultSecretRef(path, written), nil
}

// GetStorageIntegration reads a tenant storage-integration secret from Vault
// by reference.
func (s *VaultTenantResourceSecretStore) GetStorageIntegration(ctx context.Context, tenantID uuid.UUID, storageRef string) (StorageIntegrationSecret, error) {
	path, version := resolveVaultSecretRef(storageIntegrationVaultPath(tenantID, storageRef), storageRef)
	data, err := s.readSecret(ctx, path, version)
	if err != nil {
		return StorageIntegrationSecret{}, err
	}
	accessKey, err := requiredVaultString(data, "access_key")
	if err != nil {
		return StorageIntegrationSecret{}, fmt.Errorf("control plane: read storage integration secret from vault %q: %w", path, err)
	}
	secretKey, err := requiredVaultString(data, "secret_key")
	if err != nil {
		return StorageIntegrationSecret{}, fmt.Errorf("control plane: read storage integration secret from vault %q: %w", path, err)
	}
	bucketName, err := requiredVaultString(data, "bucket_name")
	if err != nil {
		return StorageIntegrationSecret{}, fmt.Errorf("control plane: read storage integration secret from vault %q: %w", path, err)
	}
	region, err := requiredVaultString(data, "region")
	if err != nil {
		return StorageIntegrationSecret{}, fmt.Errorf("control plane: read storage integration secret from vault %q: %w", path, err)
	}
	endpointURL, err := optionalVaultString(data, "endpoint_url")
	if err != nil {
		return StorageIntegrationSecret{}, fmt.Errorf("control plane: read storage integration secret from vault %q: %w", path, err)
	}
	forcePathStyle, err := optionalVaultBool(data, "force_path_style")
	if err != nil {
		return StorageIntegrationSecret{}, fmt.Errorf("control plane: read storage integration secret from vault %q: %w", path, err)
	}
	return StorageIntegrationSecret{
		AccessKey:      accessKey,
		SecretKey:      secretKey,
		BucketName:     bucketName,
		Region:         region,
		EndpointURL:    endpointURL,
		ForcePathStyle: forcePathStyle,
	}, nil
}

// DeleteStorageIntegration removes a tenant storage-integration secret from
// Vault. Missing secrets are treated as success for idempotent teardown.
func (s *VaultTenantResourceSecretStore) DeleteStorageIntegration(ctx context.Context, tenantID uuid.UUID, storageRef string) error {
	path, _ := resolveVaultSecretRef(storageIntegrationVaultPath(tenantID, storageRef), storageRef)
	if err := WrapDeleteError(path, s.client.KVv2(s.mountPath).DeleteMetadata(ctx, path)); err != nil {
		return fmt.Errorf("control plane: delete storage integration secret: %w", err)
	}
	return nil
}

// PutWebhookEndpoint writes a tenant webhook-endpoint signing secret to
// Vault, returning a versioned reference for durable storage.
func (s *VaultTenantResourceSecretStore) PutWebhookEndpoint(ctx context.Context, tenantID uuid.UUID, webhookRef string, secret WebhookEndpointSecret) (string, error) {
	path, _ := resolveVaultSecretRef(webhookEndpointVaultPath(tenantID, webhookRef), webhookRef)
	written, err := s.client.KVv2(s.mountPath).Put(ctx, path, map[string]any{
		"signing_secret": secret.SigningSecret,
		"signing_kid":    secret.SigningKID,
	})
	if err != nil {
		return "", fmt.Errorf("control plane: write webhook endpoint secret to vault %q: %w", path, err)
	}
	return versionedVaultSecretRef(path, written), nil
}

// GetWebhookEndpoint reads a tenant webhook-endpoint signing secret from
// Vault by reference.
func (s *VaultTenantResourceSecretStore) GetWebhookEndpoint(ctx context.Context, tenantID uuid.UUID, webhookRef string) (WebhookEndpointSecret, error) {
	path, version := resolveVaultSecretRef(webhookEndpointVaultPath(tenantID, webhookRef), webhookRef)
	data, err := s.readSecret(ctx, path, version)
	if err != nil {
		return WebhookEndpointSecret{}, err
	}
	secret, err := requiredVaultString(data, "signing_secret")
	if err != nil {
		return WebhookEndpointSecret{}, fmt.Errorf("control plane: read webhook endpoint secret from vault %q: %w", path, err)
	}
	kid, err := requiredVaultString(data, "signing_kid")
	if err != nil {
		return WebhookEndpointSecret{}, fmt.Errorf("control plane: read webhook endpoint secret from vault %q: %w", path, err)
	}
	return WebhookEndpointSecret{SigningSecret: secret, SigningKID: kid}, nil
}

// PutWebhookEndpointCredential writes a webhook endpoint's third-party
// credential value to its own Vault entry at path, returning a versioned
// reference. It is kept apart from the signing secret so rotating one never
// rewrites the other.
func (s *VaultTenantResourceSecretStore) PutWebhookEndpointCredential(ctx context.Context, _ uuid.UUID, path, value string) (string, error) {
	written, err := s.client.KVv2(s.mountPath).Put(ctx, path, map[string]any{"credential_value": value})
	if err != nil {
		return "", fmt.Errorf("control plane: write webhook endpoint credential to vault %q: %w", path, err)
	}
	return versionedVaultSecretRef(path, written), nil
}

// GetWebhookEndpointCredential reads a webhook endpoint's credential value by
// its versioned reference.
func (s *VaultTenantResourceSecretStore) GetWebhookEndpointCredential(ctx context.Context, _ uuid.UUID, ref string) (string, error) {
	path, version := resolveVaultSecretRef(ref, ref)
	data, err := s.readSecret(ctx, path, version)
	if err != nil {
		return "", err
	}
	value, err := requiredVaultString(data, "credential_value")
	if err != nil {
		return "", fmt.Errorf("control plane: read webhook endpoint credential from vault %q: %w", path, err)
	}
	return value, nil
}

// DeleteWebhookEndpoint removes a tenant webhook-endpoint secret from Vault.
// Missing secrets are treated as success for idempotent teardown.
func (s *VaultTenantResourceSecretStore) DeleteWebhookEndpoint(ctx context.Context, tenantID uuid.UUID, webhookRef string) error {
	path, _ := resolveVaultSecretRef(webhookEndpointVaultPath(tenantID, webhookRef), webhookRef)
	if err := WrapDeleteError(path, s.client.KVv2(s.mountPath).DeleteMetadata(ctx, path)); err != nil {
		return fmt.Errorf("control plane: delete webhook endpoint secret: %w", err)
	}
	return nil
}

func (s *VaultTenantResourceSecretStore) readSecret(ctx context.Context, path string, version int) (map[string]any, error) {
	var secret *vaultapi.KVSecret
	var err error
	if version > 0 {
		secret, err = s.client.KVv2(s.mountPath).GetVersion(ctx, path, version)
	} else {
		secret, err = s.client.KVv2(s.mountPath).Get(ctx, path)
	}
	if err != nil {
		return nil, fmt.Errorf("control plane: %w", WrapReadError(path, err))
	}
	if secret == nil || secret.Data == nil {
		return nil, fmt.Errorf("control plane: vault secret %q is empty: %w", path, ErrInvalid)
	}
	return secret.Data, nil
}

func resolveVaultSecretRef(fallbackPath, value string) (string, int) {
	value = strings.TrimSpace(value)
	if !strings.Contains(value, "/") {
		return fallbackPath, 0
	}
	path, rawVersion, found := strings.Cut(value, "#v=")
	if !found {
		return path, 0
	}
	version, err := strconv.Atoi(rawVersion)
	if err != nil || version < 1 {
		return path, 0
	}
	return path, version
}

func versionedVaultSecretRef(path string, secret *vaultapi.KVSecret) string {
	if secret == nil || secret.VersionMetadata == nil || secret.VersionMetadata.Version < 1 {
		return path
	}
	return path + "#v=" + strconv.Itoa(secret.VersionMetadata.Version)
}

func identityProviderSecretVaultPath(tenantID uuid.UUID, providerRef string) string {
	return "tenants/" + tenantID.String() + "/integrations/identity-providers/" + strings.TrimSpace(providerRef)
}

func smtpRelayVaultPath(tenantID uuid.UUID, relayRef string) string {
	return "tenants/" + tenantID.String() + "/integrations/smarthost/" + strings.TrimSpace(relayRef)
}

func storageIntegrationVaultPath(tenantID uuid.UUID, storageRef string) string {
	return "tenants/" + tenantID.String() + "/integrations/s3/" + strings.TrimSpace(storageRef)
}

func webhookEndpointVaultPath(tenantID uuid.UUID, webhookRef string) string {
	return "tenants/" + tenantID.String() + "/integrations/webhooks/" + strings.TrimSpace(webhookRef)
}

func requiredVaultString(data map[string]any, key string) (string, error) {
	raw, ok := data[key]
	if !ok {
		return "", fmt.Errorf("missing %q: %w", key, ErrInvalid)
	}
	switch value := raw.(type) {
	case string:
		if strings.TrimSpace(value) == "" {
			return "", fmt.Errorf("%q is empty: %w", key, ErrInvalid)
		}
		return value, nil
	case fmt.Stringer:
		out := value.String()
		if strings.TrimSpace(out) == "" {
			return "", fmt.Errorf("%q is empty: %w", key, ErrInvalid)
		}
		return out, nil
	default:
		return "", fmt.Errorf("%q has type %T, want string: %w", key, raw, ErrInvalid)
	}
}

func requiredVaultInt(data map[string]any, key string) (int, error) {
	raw, ok := data[key]
	if !ok {
		return 0, fmt.Errorf("missing %q: %w", key, ErrInvalid)
	}
	switch value := raw.(type) {
	case int:
		return value, nil
	case int32:
		return int(value), nil
	case int64:
		return int(value), nil
	case float64:
		return int(value), nil
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return 0, fmt.Errorf("%w: %q is not a valid integer: %w", ErrInvalid, key, err)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("%q has type %T, want integer: %w", key, raw, ErrInvalid)
	}
}

func optionalVaultString(data map[string]any, key string) (string, error) {
	raw, ok := data[key]
	if !ok || raw == nil {
		return "", nil
	}
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value), nil
	case fmt.Stringer:
		return strings.TrimSpace(value.String()), nil
	default:
		return "", fmt.Errorf("%q has type %T, want string: %w", key, raw, ErrInvalid)
	}
}

func optionalVaultBool(data map[string]any, key string) (bool, error) {
	raw, ok := data[key]
	if !ok || raw == nil {
		return false, nil
	}
	switch value := raw.(type) {
	case bool:
		return value, nil
	case string:
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return false, nil
		}
		parsed, err := strconv.ParseBool(trimmed)
		if err != nil {
			return false, fmt.Errorf("%w: %q is not a valid bool: %w", ErrInvalid, key, err)
		}
		return parsed, nil
	default:
		return false, fmt.Errorf("%q has type %T, want bool: %w", key, raw, ErrInvalid)
	}
}
