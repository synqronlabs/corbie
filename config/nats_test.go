// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveNATSSecretsResolvesUsernameAndPassword(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "config.local.secrets.yaml")
	err := os.WriteFile(secretFile, []byte(
		"services:\n"+
			"  smtp-egress:\n"+
			"    nats:\n"+
			"      url: \"tls://nats.internal:4222\"\n"+
			"      username: \"smtp-egress\"\n"+
			"      password: \"nats-password\"\n",
	), 0o600)
	require.NoError(t, err)
	provider, err := NewLocalSecretProvider(secretFile)
	require.NoError(t, err)

	resolved, err := ResolveNATSSecrets(context.Background(), provider, "smtp-egress", NATS{
		URLRef:      SecretRef{Path: "services/{service}/nats", Field: "url"},
		UsernameRef: SecretRef{Path: "services/{service}/nats", Field: "username"},
		PasswordRef: SecretRef{Path: "services/{service}/nats", Field: "password"},
		InboxPrefix: "_INBOX.corbie.{service}",
	})
	require.NoError(t, err)
	assert.Equal(t, "tls://nats.internal:4222", resolved.URL)
	assert.Equal(t, "smtp-egress", resolved.Username)
	assert.Equal(t, "nats-password", resolved.Password)
	assert.Equal(t, "_INBOX.corbie.smtp-egress", resolved.InboxPrefix)
}

func TestResolveNATSTierSecretsIsOptional(t *testing.T) {
	// A deployment without a client tier is valid: the stream owner then leaves the
	// tier's mirror to whoever owns that tier.
	resolved, err := ResolveNATSTierSecrets(context.Background(), &LocalSecretProvider{}, "nats-bootstrap", NATSTier{})
	require.NoError(t, err)
	assert.False(t, resolved.Configured())
	assert.Empty(t, resolved.URL)
}

func TestResolveNATSTierSecretsResolvesTierCredentials(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "config.local.secrets.yaml")
	err := os.WriteFile(secretFile, []byte(
		"services:\n"+
			"  nats-bootstrap:\n"+
			"    nats_client_tier:\n"+
			"      url: \"nats://nats-client-headless:4222\"\n"+
			"      username: \"nats-bootstrap-tier\"\n"+
			"      password: \"tier-password\"\n",
	), 0o600)
	require.NoError(t, err)
	provider, err := NewLocalSecretProvider(secretFile)
	require.NoError(t, err)

	resolved, err := ResolveNATSTierSecrets(context.Background(), provider, "nats-bootstrap", NATSTier{
		URLRef:         SecretRef{Path: "services/{service}/nats_client_tier", Field: "url"},
		UsernameRef:    SecretRef{Path: "services/{service}/nats_client_tier", Field: "username"},
		PasswordRef:    SecretRef{Path: "services/{service}/nats_client_tier", Field: "password"},
		ConnectTimeout: 5,
		OriginDomain:   " corbie ",
	})
	require.NoError(t, err)
	require.True(t, resolved.Configured())
	assert.Equal(t, "nats://nats-client-headless:4222", resolved.URL)
	assert.Equal(t, "nats-bootstrap-tier", resolved.Username)
	assert.Equal(t, "tier-password", resolved.Password)
	// The origin domain is trimmed, because it is interpolated into a subject.
	assert.Equal(t, "corbie", resolved.OriginDomain)

	connection := resolved.ConnectionConfig("staging")
	assert.Equal(t, "nats://nats-client-headless:4222", connection.URL)
	assert.Equal(t, "staging", connection.Environment)
	assert.Equal(t, 5*time.Second, connection.Timeout)
	// The tier's in-cluster client port is plaintext; public clients terminate TLS
	// at the ingress in front of the websocket listener.
	assert.Empty(t, connection.TLSCAFile)
	assert.Empty(t, connection.TLSServerName)
}

func TestResolveNATSTierSecretsRequiresBothCredentialRefs(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{"bootstrap": map[string]any{"tier": map[string]any{"url": "nats://tier:4222"}}},
	}}
	_, err := ResolveNATSTierSecrets(context.Background(), provider, "bootstrap", NATSTier{
		URLRef:       SecretRef{Path: "services/bootstrap/tier", Field: "url"},
		UsernameRef:  SecretRef{Path: "services/bootstrap/tier", Field: "username"},
		OriginDomain: "corbie",
	})
	require.Error(t, err)
}

func TestResolveNATSTierSecretsAllowsAConnectionWithoutAMirrorOrigin(t *testing.T) {
	// A consumer-only client of the tier manages consumers and never follows the
	// mirror, so it has no origin domain; only the mirror owner requires one, and it
	// is rejected at the point the mirror specification is built.
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{"bootstrap": map[string]any{"tier": map[string]any{
			"url": "nats://tier:4222", "username": "u", "password": "p",
		}}},
	}}
	resolved, err := ResolveNATSTierSecrets(context.Background(), provider, "bootstrap", NATSTier{
		URLRef:      SecretRef{Path: "services/bootstrap/tier", Field: "url"},
		UsernameRef: SecretRef{Path: "services/bootstrap/tier", Field: "username"},
		PasswordRef: SecretRef{Path: "services/bootstrap/tier", Field: "password"},
	})
	require.NoError(t, err)
	assert.True(t, resolved.Configured())
	assert.Empty(t, resolved.OriginDomain)
}

func TestResolveNATSSecretsRequiresServiceForInboxTemplate(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{"shared": map[string]any{"nats": map[string]any{"url": "nats://localhost:4222"}}},
	}}
	_, err := ResolveNATSSecrets(context.Background(), provider, "", NATS{
		URLRef:      SecretRef{Path: "services/shared/nats", Field: "url"},
		InboxPrefix: "_INBOX.corbie.{service}",
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "requires a service name")
}

func TestResolveNATSSecretsRequiresCompleteAuthenticationRefs(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"smtp-egress": map[string]any{
				"nats": map[string]any{"url": "nats://localhost:4222"},
			},
		},
	}}

	_, err := ResolveNATSSecrets(context.Background(), provider, "smtp-egress", NATS{
		URLRef:      SecretRef{Path: "services/{service}/nats", Field: "url"},
		UsernameRef: SecretRef{Path: "services/{service}/nats", Field: "username"},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "must both be set")
}

func TestNATSConnectionConfig(t *testing.T) {
	got := (NATS{
		URL:            "tls://nats.internal:4222",
		CredsFile:      "/run/nats/service.creds",
		InboxPrefix:    "_INBOX.corbie.service-user",
		TLSCAFile:      "/run/nats/ca.crt",
		TLSServerName:  "nats.staging.internal",
		Username:       "service-user",
		Password:       "service-password",
		ConnectTimeout: 12,
	}).ConnectionConfig("staging")

	assert.Equal(t, "tls://nats.internal:4222", got.URL)
	assert.Equal(t, "staging", got.Environment)
	assert.Equal(t, 12*time.Second, got.Timeout)
	assert.Equal(t, "/run/nats/service.creds", got.CredsFile)
	assert.Equal(t, "_INBOX.corbie.service-user", got.InboxPrefix)
	assert.Equal(t, "/run/nats/ca.crt", got.TLSCAFile)
	assert.Equal(t, "nats.staging.internal", got.TLSServerName)
	assert.Equal(t, "service-user", got.Username)
	assert.Equal(t, "service-password", got.Password)
}
