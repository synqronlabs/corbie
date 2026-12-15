// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"uuid"

	"github.com/hashicorp/golang-lru/v2/expirable"

	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

const (
	// endpointCacheTTL is how long resolved signing material is reused, and so how long a rotated
	// secret or a changed credential takes to reach delivery.
	endpointCacheTTL  = 30 * time.Second
	endpointCacheSize = 4096
)

// errNoSigningSecret is an endpoint whose signing secret is missing; its events wait for one.
var errNoSigningSecret = errors.New("webhook endpoint has no signing secret")

// Secrets reads webhook endpoint secrets from OpenBao. *secrets.VaultTenantResourceSecretStore
// implements it. Every read is scoped to the endpoint's workspace.
type Secrets interface {
	GetWebhookEndpoint(ctx context.Context, tenantID uuid.UUID, ref string) (secrets.WebhookEndpointSecret, error)
	GetWebhookEndpointCredential(ctx context.Context, tenantID uuid.UUID, ref string) (string, error)
}

// endpoint is a webhook endpoint ready to deliver to: where, and how each request is authenticated.
type endpoint struct {
	url        string
	signingKID string
	secret     string
	// credentialHeader and credentialValue, when set, replace the signature: the endpoint is a
	// third-party service that authenticates callers with a stored header.
	credentialHeader string
	credentialValue  string
}

// endpointKey identifies resolved signing material. The vault paths are part of it, so a
// rotation that moves the secret is resolved at once rather than after the TTL.
type endpointKey struct {
	webhookID      uuid.UUID
	vaultPath      string
	credentialPath string
}

// endpoints resolves and caches the signing material of the endpoints being delivered to.
type endpoints struct {
	secrets Secrets
	cache   *expirable.LRU[endpointKey, endpoint]
}

func newEndpoints(store Secrets) *endpoints {
	return &endpoints{secrets: store, cache: expirable.NewLRU[endpointKey, endpoint](endpointCacheSize, nil, endpointCacheTTL)}
}

// resolve returns the endpoint a subscription delivers to, with its secret or credential.
func (e *endpoints) resolve(ctx context.Context, row db.ListWebhookSubscriptionTargetsRow) (endpoint, error) {
	key := endpointKey{webhookID: row.WebhookID, vaultPath: row.VaultPath}
	if row.CredentialVaultPath != nil {
		key.credentialPath = *row.CredentialVaultPath
	}
	if cached, ok := e.cache.Get(key); ok {
		cached.url = row.TargetUrl
		return cached, nil
	}
	resolved, err := e.load(ctx, row)
	if err != nil {
		return endpoint{}, err
	}
	e.cache.Add(key, resolved)
	return resolved, nil
}

func (e *endpoints) load(ctx context.Context, row db.ListWebhookSubscriptionTargetsRow) (endpoint, error) {
	secret, err := e.secrets.GetWebhookEndpoint(ctx, row.TenantID, row.VaultPath)
	if err != nil {
		return endpoint{}, fmt.Errorf("read webhook endpoint signing secret: %w", err)
	}
	if strings.TrimSpace(secret.SigningSecret) == "" {
		return endpoint{}, errNoSigningSecret
	}
	resolved := endpoint{url: row.TargetUrl, signingKID: strings.TrimSpace(secret.SigningKID), secret: secret.SigningSecret}
	if resolved.signingKID == "" {
		resolved.signingKID = row.SigningKid
	}
	if row.CredentialHeader != nil && row.CredentialVaultPath != nil {
		value, err := e.secrets.GetWebhookEndpointCredential(ctx, row.TenantID, *row.CredentialVaultPath)
		if err != nil {
			return endpoint{}, fmt.Errorf("read webhook endpoint credential: %w", err)
		}
		resolved.credentialHeader, resolved.credentialValue = *row.CredentialHeader, value
	}
	return resolved, nil
}
