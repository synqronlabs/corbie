// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

func TestCreateReturnsTheSigningSecretOnceAndStoresIt(t *testing.T) {
	f := newFixture(t)

	issued, err := f.svc.Create(context.Background(), f.tenant, CreateInput{
		WebhookRef: "risk", DisplayName: "Risk", TargetURL: "https://example.com/hooks/risk",
	})
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(issued.Secret, "whsec_"), "a signing secret keeps its wire prefix")
	assert.True(t, strings.HasPrefix(issued.Endpoint.SigningKid, "whk_"), "the key ID keeps its wire prefix")
	assert.True(t, issued.Endpoint.IsActive, "a created endpoint is active")
	assert.True(t, issued.Endpoint.SecretPresent)

	require.Len(t, f.secrets.signing, 1, "exactly one secret version was written")
	for ref, stored := range f.secrets.signing {
		assert.Equal(t, issued.Secret, stored.SigningSecret, "the returned secret is the stored one")
		assert.Equal(t, f.store.created.VaultPath+"#v=1", ref)
		assert.Contains(t, ref, "/versions/")
	}
	assert.Equal(t, issued.Endpoint.VaultPath, f.store.row.VaultPath,
		"the endpoint names the versioned entry, not the plain path")

	require.Len(t, f.store.enqueued, 1)
	assert.Equal(t, f.store.created.VaultPath, f.store.enqueued[0].VaultPath, "the staged path is cleaned up unless kept")
	assert.Equal(t, kindSigningSecret, f.store.enqueued[0].ResourceKind)
	assert.Equal(t, fixtureNow.Add(stagedSecretCleanupDelay), f.store.enqueued[0].AvailableAt)
	assert.Equal(t, []string{f.store.created.VaultPath}, f.store.cancelled, "activation keeps the new version")
}

func TestCreateRefusesAnEndpointOverTheQuota(t *testing.T) {
	f := newFixture(t)
	f.store.quotas.MaxHTTPEndpoints = 1
	f.store.usage.HTTPEndpoints = 1

	_, err := f.svc.Create(context.Background(), f.tenant, CreateInput{
		WebhookRef: "risk", DisplayName: "Risk", TargetURL: "https://example.com/hooks/risk",
	})
	require.ErrorIs(t, err, ErrQuotaExceeded)
	assert.Equal(t, 0, f.store.creates, "nothing is inserted")
	assert.Empty(t, f.secrets.signing)
}

func TestCreateAllowsAnUnlimitedQuota(t *testing.T) {
	f := newFixture(t)
	f.store.quotas.MaxHTTPEndpoints = -1
	f.store.usage.HTTPEndpoints = 1 << 20

	_, err := f.svc.Create(context.Background(), f.tenant, CreateInput{
		WebhookRef: "risk", DisplayName: "Risk", TargetURL: "https://example.com/hooks/risk",
	})
	require.NoError(t, err)
}

func TestCreateRollsBackTheRowWhenTheSecretWriteFails(t *testing.T) {
	f := newFixture(t)
	f.secrets.putErr = errors.New("vault is unreachable")

	_, err := f.svc.Create(context.Background(), f.tenant, CreateInput{
		WebhookRef: "risk", DisplayName: "Risk", TargetURL: "https://example.com/hooks/risk",
	})
	require.Error(t, err)
	require.Len(t, f.store.deleted, 1, "the row is removed")
	assert.Equal(t, f.store.created.ID, f.store.deleted[0].ID)
	assert.Empty(t, f.secrets.deleted, "no secret was written, so none is deleted")
}

func TestCreateRollsBackEverythingWhenActivationFails(t *testing.T) {
	f := newFixture(t)
	f.store.writeErr = errors.New("database is unavailable")

	_, err := f.svc.Create(context.Background(), f.tenant, CreateInput{
		WebhookRef: "risk", DisplayName: "Risk", TargetURL: "https://example.com/hooks/risk",
	})
	require.Error(t, err)
	require.Len(t, f.store.deleted, 1)
	assert.Equal(t, []string{f.store.created.VaultPath}, f.secrets.deleted,
		"the secret of an endpoint that does not exist is deleted")
}

func TestCreateMapsAUniqueViolationToAlreadyExists(t *testing.T) {
	f := newFixture(t)
	f.store.createErr = &pgconn.PgError{Code: "23505", ConstraintName: "webhook_endpoints_tenant_id_webhook_ref_key"}

	_, err := f.svc.Create(context.Background(), f.tenant, CreateInput{
		WebhookRef: "risk", DisplayName: "Risk", TargetURL: "https://example.com/hooks/risk",
	})
	require.ErrorIs(t, err, ErrAlreadyExists)
}

func TestCreateValidatesItsInput(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []CreateInput{
		{WebhookRef: "", DisplayName: "Risk", TargetURL: "https://example.com/hook"},
		{WebhookRef: "not a ref", DisplayName: "Risk", TargetURL: "https://example.com/hook"},
		{WebhookRef: "risk", DisplayName: " ", TargetURL: "https://example.com/hook"},
		{WebhookRef: "risk", DisplayName: "Risk", TargetURL: "http://example.com/hook"},
	} {
		_, err := f.svc.Create(context.Background(), f.tenant, tc)
		require.Error(t, err, "%+v", tc)
	}
	assert.Empty(t, f.secrets.signing, "nothing is written for a refused request")
	assert.Equal(t, 0, f.store.creates)
}

func TestUpdateRevalidatesTheTargetURL(t *testing.T) {
	f := newFixture(t)

	_, err := f.svc.Update(context.Background(), f.tenant, f.store.row.ID, UpdateInput{
		DisplayName: "Risk again", TargetURL: "https://10.0.0.5/hook",
	})
	require.Error(t, err)
	assert.Empty(t, f.store.updated.DisplayName, "a refused update is not written")

	row, err := f.svc.Update(context.Background(), f.tenant, f.store.row.ID, UpdateInput{
		DisplayName: "Risk again", TargetURL: "https://example.com/hooks/again",
	})
	require.NoError(t, err)
	assert.Equal(t, "Risk again", row.DisplayName)
	assert.Equal(t, "https://example.com/hooks/again", row.TargetUrl)
	assert.NotEqual(t, db.WebhookEndpoint{}, row)
}
