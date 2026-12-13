// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"context"
	"log/slog"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
)

// storageOperations is the slice of the generated interface this resource answers.
type storageOperations interface {
	ListStorageIntegrations(context.Context, gen.ListStorageIntegrationsParams) (gen.ListStorageIntegrationsRes, error)
	CreateStorageIntegration(context.Context, *gen.CreateStorageIntegrationRequest, gen.CreateStorageIntegrationParams) (gen.CreateStorageIntegrationRes, error)
	GetStorageIntegration(context.Context, gen.GetStorageIntegrationParams) (gen.GetStorageIntegrationRes, error)
	GetStorageIntegrationByRef(context.Context, gen.GetStorageIntegrationByRefParams) (gen.GetStorageIntegrationByRefRes, error)
	UpdateStorageIntegration(context.Context, *gen.UpdateStorageIntegrationRequest, gen.UpdateStorageIntegrationParams) (gen.UpdateStorageIntegrationRes, error)
	SetStorageIntegrationActive(context.Context, *gen.SetIntegrationActiveRequest, gen.SetStorageIntegrationActiveParams) (gen.SetStorageIntegrationActiveRes, error)
	DeleteStorageIntegration(context.Context, gen.DeleteStorageIntegrationParams) (gen.DeleteStorageIntegrationRes, error)
}

var _ storageOperations = (*Handler)(nil)

func newTestHandler(t *testing.T, store *fakeStore, secretStore *fakeSecrets) *Handler {
	t.Helper()
	errs, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	return NewHandler(newTestService(t, store, secretStore), errs)
}

func TestCreateStorageIntegrationAnswersWithItsLocation(t *testing.T) {
	store := newFakeStore()
	handler := newTestHandler(t, store, &fakeSecrets{})
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})

	res, err := handler.CreateStorageIntegration(ctx, &gen.CreateStorageIntegrationRequest{
		StorageRef: "archive", DisplayName: "Archive", AccessKey: "access", SecretKey: "secret",
		BucketName: "bucket", Region: "us-east-1", EndpointURL: "", ForcePathStyle: false,
	}, gen.CreateStorageIntegrationParams{Slug: "acme"})
	require.NoError(t, err)

	created, ok := res.(*gen.StorageIntegrationHeaders)
	require.True(t, ok)
	require.True(t, created.Location.Set)
	assert.Equal(t, "/v1/tenants/acme/storage-integrations/"+store.created.ID.String(), created.Location.Value)
	assert.True(t, created.Response.IsActive)
	assert.True(t, created.Response.CredentialsPresent)
	assert.Equal(t, "archive", created.Response.StorageRef)
}

func TestCreateStorageIntegrationAnswersValidationWithAProblem(t *testing.T) {
	handler := newTestHandler(t, newFakeStore(), &fakeSecrets{})
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})

	res, err := handler.CreateStorageIntegration(ctx, &gen.CreateStorageIntegrationRequest{
		StorageRef: "archive", DisplayName: "Archive", AccessKey: "access", SecretKey: "secret",
		BucketName: " ", Region: "us-east-1",
	}, gen.CreateStorageIntegrationParams{Slug: "acme"})
	require.NoError(t, err)

	invalid, ok := res.(*gen.UnprocessableContentHeaders)
	require.True(t, ok, "an invalid body answers 422")
	assert.Equal(t, "validation_failed", invalid.Response.Code)
	require.Len(t, invalid.Response.Errors, 1)
	assert.Equal(t, "/bucket_name", invalid.Response.Errors[0].Pointer.Value)
}

func TestGetStorageIntegrationMapsAMissingRowToNotFound(t *testing.T) {
	store := newFakeStore()
	store.getErr = pgx.ErrNoRows
	handler := newTestHandler(t, store, &fakeSecrets{})
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})

	res, err := handler.GetStorageIntegration(ctx, gen.GetStorageIntegrationParams{IntegrationID: uuid.New()})
	require.NoError(t, err)

	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok, "a missing integration answers 404")
	assert.Equal(t, "storage_integration_not_found", notFound.Response.Code)
	assert.Equal(t, 404, notFound.Response.Status)
}
