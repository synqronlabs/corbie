// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package secrets

import (
	"context"
	"fmt"
	"strings"

	"uuid"

	vaultapi "github.com/hashicorp/vault/api"
)

// VaultDomainKeyStore stores DKIM private keys in Vault KV v2.
type VaultDomainKeyStore struct {
	client    *vaultapi.Client
	mountPath string
}

// DKIMPrivateKeys maps DKIM selector names to private key material fetched
// from Vault. Keys are server-side only and never leave the control plane.
type DKIMPrivateKeys = map[string]string

// NewVaultDomainKeyStore returns a Vault-backed domain key store.
func NewVaultDomainKeyStore(client *vaultapi.Client, mountPath string) (*VaultDomainKeyStore, error) {
	if client == nil {
		return nil, fmt.Errorf("control plane: vault client is nil")
	}
	mountPath = strings.TrimSpace(mountPath)
	if mountPath == "" {
		mountPath = "secret"
	}
	return &VaultDomainKeyStore{client: client, mountPath: mountPath}, nil
}

// PutDKIMKeys writes both selectors' DKIM private keys for a tenant domain
// to its Vault path, overwriting any prior keys.
func (s *VaultDomainKeyStore) PutDKIMKeys(ctx context.Context, tenantID, domainID uuid.UUID, keys DKIMKeyPairSet) error {
	path := domainDKIMVaultPath(tenantID, domainID)
	_, err := s.client.KVv2(s.mountPath).Put(ctx, path, map[string]any{
		"s1_private_key": keys.Selector1PrivateKeyPEM,
		"s2_private_key": keys.Selector2PrivateKeyPEM,
	})
	if err != nil {
		return fmt.Errorf("control plane: write DKIM keys to vault %q: %w", path, err)
	}
	return nil
}

// DeleteDKIMKeys removes a tenant domain's DKIM keys from Vault. Missing
// keys are treated as success for idempotent teardown.
func (s *VaultDomainKeyStore) DeleteDKIMKeys(ctx context.Context, tenantID, domainID uuid.UUID) error {
	path := domainDKIMVaultPath(tenantID, domainID)
	if err := WrapDeleteError(path, s.client.KVv2(s.mountPath).DeleteMetadata(ctx, path)); err != nil {
		return fmt.Errorf("control plane: delete DKIM keys: %w", err)
	}
	return nil
}

// GetDKIMPrivateKeys reads a tenant domain's DKIM private keys from Vault
// for signing. Empty or missing keys return an error.
func (s *VaultDomainKeyStore) GetDKIMPrivateKeys(ctx context.Context, tenantID, domainID uuid.UUID) (DKIMPrivateKeys, error) {
	path := domainDKIMVaultPath(tenantID, domainID)
	secret, err := s.client.KVv2(s.mountPath).Get(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("control plane: %w", WrapReadError(path, err))
	}
	if secret == nil || secret.Data == nil {
		return nil, fmt.Errorf("control plane: DKIM keys at vault path %q are empty: %w", path, ErrInvalid)
	}

	keys := make(DKIMPrivateKeys, 2)
	for _, field := range []string{"s1_private_key", "s2_private_key"} {
		value, ok := secret.Data[field]
		if !ok {
			return nil, fmt.Errorf("control plane: DKIM key field %q missing at vault path %q: %w", field, path, ErrInvalid)
		}
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return nil, fmt.Errorf("control plane: DKIM key field %q at vault path %q is invalid: %w", field, path, ErrInvalid)
		}
		keys[field] = text
	}

	return keys, nil
}

func domainDKIMVaultPath(tenantID, domainID uuid.UUID) string {
	return "tenants/" + tenantID.String() + "/domains/" + domainID.String() + "/dkim"
}
