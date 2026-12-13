// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"testing"

	vaultapi "github.com/hashicorp/vault/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateVaultAuth(t *testing.T) {
	tests := []struct {
		name    string
		env     string
		vault   VaultBoot
		wantErr string
	}{
		{
			name: "development allows sdk token fallback",
			env:  "development",
		},
		{
			name:    "non-development requires approle",
			env:     "staging",
			vault:   VaultBoot{},
			wantErr: "VAULT_ROLE_ID and VAULT_SECRET_ID must be set",
		},
		{
			name:    "role id requires secret id",
			env:     "production",
			vault:   VaultBoot{RoleID: "role"},
			wantErr: "VAULT_SECRET_ID must be set",
		},
		{
			name:    "secret id requires role id",
			env:     "production",
			vault:   VaultBoot{SecretID: "secret"},
			wantErr: "VAULT_SECRET_ID requires VAULT_ROLE_ID",
		},
		{
			name:    "negative renewal increment rejected",
			env:     "production",
			vault:   VaultBoot{RoleID: "role", SecretID: "secret", RenewIncrementSeconds: -1},
			wantErr: "VAULT_RENEW_INCREMENT_SECONDS must be non-negative",
		},
		{
			name:  "non-development accepts approle",
			env:   "production",
			vault: VaultBoot{RoleID: "role", SecretID: "secret"},
		},
		{
			name:  "non-development accepts kubernetes auth",
			env:   "production",
			vault: VaultBoot{KubernetesRole: "corbie-mta"},
		},
		{
			name:    "kubernetes auth and approle are exclusive",
			env:     "production",
			vault:   VaultBoot{RoleID: "role", SecretID: "secret", KubernetesRole: "corbie-mta"},
			wantErr: "set VAULT_KUBERNETES_ROLE or VAULT_ROLE_ID and VAULT_SECRET_ID, not both",
		},
		{
			name:    "kubernetes auth and a lone secret id are exclusive",
			env:     "development",
			vault:   VaultBoot{SecretID: "secret", KubernetesRole: "corbie-mta"},
			wantErr: "not both",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateVaultAuth(tt.env, tt.vault)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestNewManagedVaultClient_DevelopmentTokenFallback(t *testing.T) {
	client, err := NewManagedVaultClient(context.Background(), &Bootstrap{
		Env:   "development",
		Vault: VaultBoot{MountPath: "secret"},
	})
	require.NoError(t, err)
	require.NotNil(t, client.Client())
	require.NoError(t, client.Close())
	require.NoError(t, client.Close())
}

func TestValidateManagedSecret(t *testing.T) {
	require.NoError(t, validateManagedSecret("approle", &vaultapi.Secret{Auth: &vaultapi.SecretAuth{
		ClientToken:   "token",
		LeaseDuration: 3600,
		Renewable:     true,
	}}, true))

	err := validateManagedSecret("approle", &vaultapi.Secret{Auth: &vaultapi.SecretAuth{
		ClientToken:   "token",
		LeaseDuration: 3600,
		Renewable:     false,
	}}, true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "approle login returned a non-renewable token")

	err = validateManagedSecret("kubernetes", &vaultapi.Secret{Auth: &vaultapi.SecretAuth{
		ClientToken:   "token",
		LeaseDuration: 0,
		Renewable:     true,
	}}, true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "kubernetes login returned a token without a lease duration")
}
