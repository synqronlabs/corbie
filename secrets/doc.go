// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package secrets keeps the secret values Corbie stores outside Postgres, in OpenBao through the
// Vault KV v2 API: a workspace's resource secrets (SMTP relay credentials, storage integration and
// webhook endpoint secrets, identity provider client secrets) in VaultTenantResourceSecretStore,
// and a domain's DKIM private keys in VaultDomainKeyStore. Database rows hold references to these
// secrets, never their values. The package also defines the errors the stores share.
//
// It does not authorize: every path is scoped by tenant ID, and callers check that the tenant owns
// the resource before reading or writing its secret.
package secrets
