// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
)

func TestHandlerMapsAMissingEndpointToNotFound(t *testing.T) {
	f := newFixture(t)
	f.store.readErr = pgx.ErrNoRows
	h := NewHandler(f.svc, errorsTable(t))
	ctx := tenant.WithTenant(context.Background(), f.tenant)

	res, err := h.GetWebhookEndpoint(ctx, gen.GetWebhookEndpointParams{EndpointID: f.store.row.ID})
	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.Truef(t, ok, "response = %T", res)
	assert.Equal(t, "webhook_endpoint_not_found", notFound.Response.Code)
	assert.Equal(t, 404, notFound.Response.Status)
}

func TestHandlerMapsAReferencedDeactivationToConflict(t *testing.T) {
	f := newFixture(t)
	f.store.references = 1
	h := NewHandler(f.svc, errorsTable(t))
	ctx := tenant.WithTenant(context.Background(), f.tenant)

	res, err := h.SetWebhookEndpointActive(ctx, &gen.SetIntegrationActiveRequest{IsActive: false},
		gen.SetWebhookEndpointActiveParams{Slug: "acme", EndpointID: f.store.row.ID})
	require.NoError(t, err)
	conflict, ok := res.(*gen.ConflictHeaders)
	require.Truef(t, ok, "response = %T", res)
	assert.Equal(t, "webhook_endpoint_referenced", conflict.Response.Code)
	assert.Equal(t, 409, conflict.Response.Status)
}

func TestHandlerNeverReturnsTheSecretFromGet(t *testing.T) {
	f := newFixture(t)
	h := NewHandler(f.svc, errorsTable(t))
	ctx := tenant.WithTenant(context.Background(), f.tenant)

	res, err := h.GetWebhookEndpoint(ctx, gen.GetWebhookEndpointParams{EndpointID: f.store.row.ID})
	require.NoError(t, err)
	found, ok := res.(*gen.WebhookEndpointHeaders)
	require.Truef(t, ok, "response = %T", res)
	assert.True(t, found.Response.HasSigningSecret)
	assert.NotEmpty(t, found.Response.SigningKid, "the key ID is what a receiver matches the secret on")
}

func TestHandlerReportsAnInvalidCredentialAsUnprocessable(t *testing.T) {
	f := newFixture(t)
	h := NewHandler(f.svc, errorsTable(t))
	ctx := tenant.WithTenant(context.Background(), f.tenant)

	res, err := h.SetWebhookEndpointCredential(ctx,
		&gen.SetWebhookEndpointCredentialRequest{Header: gen.NewOptString("Cookie"), Value: "a=b"},
		gen.SetWebhookEndpointCredentialParams{Slug: "acme", EndpointID: f.store.row.ID})
	require.NoError(t, err)
	unprocessable, ok := res.(*gen.UnprocessableContentHeaders)
	require.Truef(t, ok, "response = %T", res)
	assert.Equal(t, "webhook_credential_invalid", unprocessable.Response.Code)
}
