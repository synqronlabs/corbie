// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/natsauth"
)

func TestOpenBaoPathsCoverEveryServiceAndCallout(t *testing.T) {
	credentials, err := natsauth.NewCredentials()
	require.NoError(t, err)
	credentials.IssuerSeed = "issuer-seed"
	credentials.XKeySeed = "xkey-seed"
	credentials.HubIssuerSeed = "hub-issuer-seed"
	credentials.HubXKeySeed = "hub-xkey-seed"

	paths := map[string]map[string]any{}
	err = writeOpenBaoPaths(context.Background(), func(_ context.Context, path string, data map[string]any) error {
		paths[path] = data
		return nil
	}, credentials, "nats://nats:4222", "nats://nats-client-headless:4222")
	require.NoError(t, err)

	for _, name := range natsauth.ServiceNames() {
		data := paths["services/"+name+"/nats"]
		require.NotNil(t, data, name)
		assert.Equal(t, name, data["username"])
		assert.Equal(t, credentials.Services[name], data["password"])
		assert.Equal(t, "nats://nats:4222", data["url"])
	}
	assert.Equal(t, "nats-bootstrap-tier", paths["services/nats/nats_client_tier"]["username"])
	assert.Equal(t, "nats://nats-client-headless:4222", paths["services/nats/nats_client_tier"]["url"])
	assert.Equal(t, "nats-control-plane-tier", paths["services/controlplane/nats_client_tier"]["username"])
	assert.Equal(t, "nats-auth-callout", paths["services/natscallout/nats"]["username"])
	assert.Equal(t, credentials.AuthCallout, paths["services/natscallout/nats"]["password"])
	assert.Equal(t, "issuer-seed", paths["services/natscallout/keys"]["issuer_seed"])
	assert.Equal(t, "xkey-seed", paths["services/natscallout/keys"]["xkey_seed"])
	assert.Equal(t, "hub-issuer-seed", paths["services/natscallout/hub"]["issuer_seed"])
	assert.Equal(t, "hub-xkey-seed", paths["services/natscallout/hub"]["xkey_seed"])
}

func TestOpenBaoPathsCoverAddedServiceUsers(t *testing.T) {
	extra := natsauth.ServiceUser{Name: "worker-x", Publish: []string{"a.b"}}
	credentials, err := natsauth.NewCredentials(extra)
	require.NoError(t, err)
	paths := map[string]map[string]any{}
	err = writeOpenBaoPaths(context.Background(), func(_ context.Context, path string, data map[string]any) error {
		paths[path] = data
		return nil
	}, credentials, "nats://nats:4222", "nats://nats-client-headless:4222", extra)
	require.NoError(t, err)
	data := paths["services/worker-x/nats"]
	require.NotNil(t, data)
	assert.Equal(t, "worker-x", data["username"])
	assert.Equal(t, credentials.Services["worker-x"], data["password"])
	assert.Equal(t, []byte(credentials.Services["worker-x"]), credentialsData(credentials, extra)["WORKER-X_PASSWORD"])
}

// A release that adds a core service runs the nats job against a Secret written by the previous
// release, which has no password for it. The job keeps every stored password and generates only
// the new one.
func TestStoredCredentialsCarryForwardToANewCoreService(t *testing.T) {
	stored := storedCredentials(t)
	secret := credentialsData(stored)
	delete(secret, "WEBHOOKS_PASSWORD")
	delete(secret, "WEBHOOKS_USERNAME")

	got, err := credentialsFromSecret(secret, nil)
	require.NoError(t, err)
	assert.Empty(t, got.Services["webhooks"])
	require.NoError(t, natsauth.FillPasswords(&got))

	assert.NotEmpty(t, got.Services["webhooks"])
	for _, name := range natsauth.ServiceNames() {
		if name != "webhooks" {
			assert.Equal(t, stored.Services[name], got.Services[name], "%s keeps its password", name)
		}
	}
	assert.Equal(t, stored.HubCallout, got.HubCallout)
}

func TestStoredCredentialsStillRequireTheCalloutMaterial(t *testing.T) {
	stored := storedCredentials(t)
	secret := credentialsData(stored)
	delete(secret, "NATS_HUB_AUTH_CALLOUT_ISSUER_SEED")

	_, err := credentialsFromSecret(secret, nil)
	require.ErrorContains(t, err, "NATS_HUB_AUTH_CALLOUT_ISSUER_SEED")
}

// storedCredentials is what a previous nats job wrote: every password and both callouts' seeds.
func storedCredentials(t *testing.T) natsauth.Credentials {
	t.Helper()
	stored, err := natsauth.NewCredentials()
	require.NoError(t, err)
	require.NoError(t, fillCallout(&stored))
	return stored
}
